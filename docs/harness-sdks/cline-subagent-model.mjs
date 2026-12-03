// Throwaway prototype for IMM-2057: can a Cline (@cline/core 0.2.0) sub-agent run on a
// different model or provider from its parent? Run behind record-proxy.mjs, with HOME,
// CLINE_DIR and CLINE_DATA_DIR pointed at scratch dirs.
// Modes:
//   configured - a workspace agent file (.cline/agents/counter.yaml) sets modelId; the
//                built-in subagent_counter tool runs it. Its baseUrl and apiKey are inherited.
//   custom     - enableSpawnAgent off; a host tool (extraTools) takes provider and model as
//                arguments chosen by the parent model, and builds the child with
//                createDelegatedAgent on its own providerId, baseUrl and apiKey.
// Usage: node cline-subagent-model.mjs <out.jsonl> <configured|custom> <portA> <portB>
import { ClineCore, createDelegatedAgent, createDelegatedAgentConfigProvider, createTool } from "@cline/core";
import fs from "node:fs";
import path from "node:path";

const [out, mode, portA, portB] = process.argv.slice(2);
const here = path.dirname(new URL(import.meta.url).pathname);
const work = fs.mkdtempSync(path.join(here, "work-"));
for (const n of ["a.txt", "b.txt", "c.txt"]) fs.writeFileSync(path.join(work, n), n);

const t0 = Date.now();
const fd = fs.openSync(out, "w");
const log = (kind, data) => fs.writeSync(fd, JSON.stringify({ t: new Date().toISOString(), ms: Date.now() - t0, kind, data }) + "\n");

// Hooks: keep only the identity fields, to see whether any of them names a model or provider.
const pick = (ctx) => ({ snapshot: ctx?.snapshot && Object.fromEntries(Object.entries(ctx.snapshot).filter(([, v]) => v === null || typeof v !== "object")) });
const hooks = {};
for (const h of ["beforeRun", "beforeModel", "afterRun"]) hooks[h] = async (ctx) => { log("hook", { hook: h, ...pick(ctx) }); return undefined; };
hooks.afterModel = async (ctx) => { log("hook", { hook: "afterModel", ...pick(ctx), modelInfo: ctx?.assistantMessage?.modelInfo }); return undefined; };

const listFiles = createTool({
  name: "list_files",
  description: "List the entries of a directory, one per line.",
  inputSchema: { type: "object", properties: { directory: { type: "string" } }, required: ["directory"] },
  execute: async ({ directory }) => fs.readdirSync(directory).sort().join("\n"),
});

const PROVIDERS = {
  A: { providerId: "ollama", baseUrl: `http://127.0.0.1:${portA}`, apiKey: "dummy-token-A" },
  B: { providerId: "openai-compatible", baseUrl: `http://127.0.0.1:${portB}/v1`, apiKey: "dummy-token-B" },
};

let extraTools = [];
let prompt;
if (mode === "configured") {
  fs.mkdirSync(path.join(work, ".cline", "agents"), { recursive: true });
  fs.writeFileSync(path.join(work, ".cline", "agents", "counter.yaml"),
    "---\nname: counter\ndescription: Counts the entries in a directory.\nproviderId: ollama\nmodelId: gpt-oss:20b\ntools: [run_commands]\n---\nYou count files. List the directory you are given with a tool, then reply with just the number of entries.\n");
  prompt = `Use the subagent_counter tool once to count the entries in ${work}. Do not list it yourself. Report the number.`;
} else {
  extraTools = [createTool({
    name: "spawn_counter",
    description: "Start a sub-agent that counts the entries in a directory, on the provider and model you choose.",
    inputSchema: { type: "object", properties: {
      directory: { type: "string" },
      provider: { type: "string", enum: ["A", "B"], description: "Which provider runs the sub-agent." },
      model: { type: "string", description: "Model id on that provider." } }, required: ["directory", "provider", "model"] },
    execute: async ({ directory, provider, model }, ctx) => {
      log("spawn", { provider, model, parentAgentId: ctx.agentId });
      const child = createDelegatedAgent({
        kind: "subagent",
        prompt: "You count files. Call list_files on the directory you are given, then reply with just the number of entries.",
        tools: [listFiles],
        parentAgentId: ctx.agentId,
        maxIterations: 6,
        configProvider: createDelegatedAgentConfigProvider({ ...PROVIDERS[provider], modelId: model, hooks }),
        onEvent: (e) => { if (e.type !== "content_update") log("child_event", { type: e.type, agentId: e.agentId, parentAgentId: e.parentAgentId, model: e.model, usage: e.usage }); },
      });
      const r = await child.run(directory);
      return r.text;
    },
  })];
  prompt = `Count the entries in ${work} by calling spawn_counter once with provider "B" and model "gpt-oss:20b". Report the number.`;
}
log("meta", { mode, prompt });

const cline = await ClineCore.create({ clientName: "imm-2057-proto", backendMode: "local",
  toolPolicies: { "*": { autoApprove: true } } });
cline.subscribe((ev) => {
  if (ev.type === "chunk") return;
  if (ev.type === "agent_event") {
    const e = ev.payload?.event || {};
    if (e.type === "content_update") return;
    // Log every scalar field of the event (no text bodies), plus the payload's own keys.
    const ef = Object.fromEntries(Object.entries(e).filter(([k, v]) => typeof v !== "object" && k !== "text" && k !== "reasoning"));
    return log("core", { type: "agent_event", teamAgentId: ev.payload?.teamAgentId, teamRole: ev.payload?.teamRole, event: ef });
  }
  if (ev.type === "session_snapshot") return log("core", { type: ev.type, model: ev.payload?.snapshot?.model, lineage: ev.payload?.snapshot?.lineage });
  log("core", { type: ev.type });
});
const timer = setTimeout(() => { log("meta", "timeout"); process.exit(3); }, 240000);
try {
  const res = await cline.start({
    config: { ...PROVIDERS.A, modelId: "qwen3.8:27b", cwd: work, mode: "act", enableTools: true,
      enableSpawnAgent: mode === "configured", enableAgentTeams: false, extraTools,
      systemPrompt: "You are a concise assistant. Delegate work to sub-agent tools when asked.",
      maxIterations: 8, hooks },
    prompt, interactive: false,
  });
  log("result", { text: res?.result?.text ?? res?.text, keys: Object.keys(res || {}) });
} catch (e) {
  log("error", String(e?.stack || e));
}
clearTimeout(timer);
await cline.dispose();
log("meta", "done");
process.exit(0);
