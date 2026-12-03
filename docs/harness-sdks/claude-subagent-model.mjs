// Throwaway prototype for IMM-2057: can a Claude Agent SDK sub-agent run on a
// different model or provider from its parent? Run behind record-proxy.mjs.
// Modes:
//   def   - the agent definition sets model to an arbitrary string (an Ollama model name).
//   alias - the definition says "inherit"; the parent is told to pass model "haiku" in the
//           Agent tool input, and ANTHROPIC_DEFAULT_HAIKU_MODEL maps haiku to a
//           "route-b/" model name that the proxy routes as a second provider.
//   freeform - like alias, but the parent is told to pass an arbitrary model string
//           ("devstral:24b") in the Agent tool input, to see whether the input accepts it.
// Usage: node claude-subagent-model.mjs <out.jsonl> <def|alias|freeform> <proxyPortA> <childModel>
import { query } from "@anthropic-ai/claude-agent-sdk";
import fs from "node:fs";
import path from "node:path";

const [out, mode, portA, childModel] = process.argv.slice(2);
const base = "/path/to/scratch/sdk-protos/claude";
const work = fs.mkdtempSync(path.join(base, "work-"));
for (const n of ["a.txt", "b.txt", "c.txt"]) fs.writeFileSync(path.join(work, n), n);
const cfg = path.join(base, "config-dir-2057");
fs.mkdirSync(cfg, { recursive: true });

const t0 = Date.now();
const fd = fs.openSync(out, "w");
const log = (kind, data) =>
  fs.writeSync(fd, JSON.stringify({ t: new Date().toISOString(), ms: Date.now() - t0, kind, data }) + "\n");
const hooks = {};
for (const h of ["SubagentStart", "SubagentStop", "PreToolUse"]) {
  hooks[h] = [{ hooks: [async (input) => { log("hook", input); return {}; }] }];
}

const prompt = mode === "freeform"
  ? `Call the Agent tool exactly once with subagent_type "counter", model "devstral:24b" and run_in_background false, asking it to count the files in ${work}. Do not count them yourself. Report the number.`
  : mode === "alias"
  ? `Call the Agent tool exactly once with subagent_type "counter", model "haiku" and run_in_background false, asking it to count the files in ${work}. Do not count them yourself. Report the number.`
  : `Call the Agent tool exactly once with subagent_type "counter" and run_in_background false, asking it to count the files in ${work}. Do not count them yourself. Report the number.`;

const env = {
  PATH: process.env.PATH,
  HOME: path.join(base, "home"),
  ANTHROPIC_BASE_URL: `http://127.0.0.1:${portA}`,
  ANTHROPIC_AUTH_TOKEN: "dummy-token-A",
  ANTHROPIC_API_KEY: "",
  ANTHROPIC_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_SONNET_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_OPUS_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_FABLE_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_HAIKU_MODEL: mode === "def" ? "qwen3.8:27b" : childModel,
  ANTHROPIC_SMALL_FAST_MODEL: "qwen3.8:27b",
  CLAUDE_CONFIG_DIR: cfg,
  CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
  DISABLE_TELEMETRY: "1",
};
log("meta", { mode, prompt, childModel, baseUrl: env.ANTHROPIC_BASE_URL });

const q = query({
  prompt,
  options: {
    cwd: work,
    env,
    model: "qwen3.8:27b",
    settingSources: [],
    maxTurns: 8,
    forwardSubagentText: true,
    agents: {
      counter: {
        description: "Counts the files in a directory and reports the number.",
        prompt: "You count files. Use the Bash tool to run `ls -1 <dir> | wc -l` on the directory you are given, then reply with just the number.",
        tools: ["Bash"],
        model: mode === "def" ? childModel : "inherit",
      },
    },
    hooks,
    canUseTool: async (_n, input) => ({ behavior: "allow", updatedInput: input }),
    stderr: (s) => log("stderr", s),
  },
});
const timer = setTimeout(() => { log("meta", "timeout"); q.interrupt().catch(() => {}); }, 240000);
try {
  for await (const m of q) {
    // Keep only what identifies agent and model, so the capture stays small.
    if (m.type === "assistant") {
      log("assistant", { parent_tool_use_id: m.parent_tool_use_id, model: m.message?.model,
        content: (m.message?.content || []).map((c) => c.type === "tool_use" ? { tool_use: c.name, input: c.input } : { [c.type]: String(c.text ?? "").slice(0, 200) }) });
    } else if (m.type === "system" && (m.subtype === "init" || m.subtype?.startsWith("task_"))) {
      log("system", m.subtype === "init" ? { subtype: "init", model: m.model, agents: m.agents } : m);
    } else if (m.type === "result") {
      log("result", { subtype: m.subtype, result: m.result, modelUsage: m.modelUsage });
    }
  }
} catch (e) {
  log("error", String(e?.stack || e));
}
clearTimeout(timer);
log("meta", "done");
