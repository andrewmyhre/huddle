// Throwaway prototype for IMM-2054: Cline SDK (@cline/core) against local Ollama.
// Run with HOME / CLINE_DIR / CLINE_DATA_DIR pointed at scratch dirs (see run.sh).
import { ClineCore } from "@cline/core";
import fs from "node:fs";
import path from "node:path";

const out = process.argv[2] || "stream.jsonl";
const here = path.dirname(new URL(import.meta.url).pathname);
const work = fs.mkdtempSync(path.join(here, "work-"));
for (const n of ["a.txt", "b.txt", "c.txt"]) fs.writeFileSync(path.join(work, n), n);
fs.mkdirSync(path.join(work, "sub"));
for (const n of ["d.txt", "e.txt"]) fs.writeFileSync(path.join(work, "sub", n), n);

const t0 = Date.now();
const fd = fs.openSync(out, "w");
const trim = (v, d = 0) => {
  if (v === null || v === undefined || typeof v !== "object") return typeof v === "string" && v.length > 600 ? v.slice(0, 600) + "..." : v;
  if (v instanceof Error) return { error: String(v) };
  if (d > 5) return "[deep]";
  if (Array.isArray(v)) return v.length > 12 ? [...v.slice(0, 12).map((x) => trim(x, d + 1)), `[+${v.length - 12}]`] : v.map((x) => trim(x, d + 1));
  const o = {};
  for (const [k, x] of Object.entries(v)) {
    if (k === "messages" || k === "systemPrompt") { o[k] = `[omitted ${k}]`; continue; }
    if (k === "snapshot" && x && typeof x === "object") {
      const s = {};
      for (const [sk, sv] of Object.entries(x)) s[sk] = sv !== null && typeof sv === "object" ? `[${Array.isArray(sv) ? "array " + sv.length : "object"}]` : sv;
      o[k] = s; continue;
    }
    o[k] = trim(x, d + 1);
  }
  return o;
};
const log = (kind, data) =>
  fs.writeSync(fd, JSON.stringify({ t: new Date().toISOString(), ms: Date.now() - t0, kind, data: trim(data) }) + "\n");

const hookNames = ["beforeRun", "afterRun", "beforeModel", "afterModel", "beforeTool", "afterTool"];
const hooks = {};
for (const h of hookNames) hooks[h] = async (ctx) => { log("hook", { hook: h, ctx }); return undefined; };

const prompt = `Use the spawn_agent tool twice, both in the same response so they run in parallel: one sub-agent counts the entries in the directory ${work}, the other counts the entries in ${work}/sub. Each sub-agent must use a tool to list its directory. Do not list the directories yourself. Then report both counts.`;
log("meta", { work, prompt });

const cline = await ClineCore.create({
  clientName: "imm-2054-proto",
  backendMode: "local",
  toolPolicies: { "*": { autoApprove: false } },
  capabilities: {
    requestToolApproval: async (req) => {
      const deny = req.toolName === "run_commands" && JSON.stringify(req.input).includes("/sub");
      log("approval", { req, decision: deny ? "deny" : "allow" });
      return deny ? { approved: false, reason: "Denied by prototype policy: shell under sub/ is not allowed." } : { approved: true };
    },
  },
});
const unsub = cline.subscribe((ev) => {
  if (ev.type === "agent_event" && ev.payload?.event?.type === "content_update") return;
  if (ev.type === "chunk") return log("core_chunk", { stream: ev.payload.stream, len: ev.payload.chunk.length });
  log("core", ev);
});
const timer = setTimeout(() => { log("meta", "timeout"); process.exit(3); }, 300000);
try {
  const res = await cline.start({
    config: {
      providerId: "ollama",
      modelId: "qwen3.8:27b",
      baseUrl: "http://192.168.77.11:11434",
      apiKey: "",
      cwd: work,
      mode: "act",
      enableTools: true,
      enableSpawnAgent: true,
      enableAgentTeams: false,
      systemPrompt: "You are a concise assistant. Delegate work with spawn_agent when asked.",
      maxIterations: 12,
      hooks,
      onTeamEvent: (e) => log("team_event", e),
    },
    prompt,
    interactive: false,
  });
  log("result", res);
} catch (e) {
  log("error", String(e?.stack || e));
}
clearTimeout(timer);
unsub();
await cline.dispose();
log("meta", "done");
process.exit(0);
