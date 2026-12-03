// Throwaway prototype for IMM-2054: Claude Agent SDK against local Ollama.
// Logs every SDK message and every hook callback, with timestamps, as JSONL.
import { query } from "@anthropic-ai/claude-agent-sdk";
import fs from "node:fs";
import path from "node:path";

const out = process.argv[2] || "stream.jsonl";
const parallel = process.argv[3] === "parallel";
const work = fs.mkdtempSync("/path/to/scratch/sdk-protos/claude/work-");
for (const n of ["a.txt", "b.txt", "c.txt"]) fs.writeFileSync(path.join(work, n), n);
fs.mkdirSync(path.join(work, "sub"));
for (const n of ["d.txt", "e.txt"]) fs.writeFileSync(path.join(work, "sub", n), n);
const cfg = path.join(path.dirname(work), "config-dir");
fs.mkdirSync(cfg, { recursive: true });

const t0 = Date.now();
const fd = fs.openSync(out, "w");
const log = (kind, data) =>
  fs.writeSync(fd, JSON.stringify({ t: new Date().toISOString(), ms: Date.now() - t0, kind, data }) + "\n");

const hookNames = ["PreToolUse", "PostToolUse", "PostToolUseFailure", "PostToolBatch", "Notification",
  "UserPromptSubmit", "SessionStart", "SessionEnd", "Stop", "StopFailure", "SubagentStart", "SubagentStop",
  "PreCompact", "PostCompact", "PermissionRequest", "PermissionDenied"];
const hooks = {};
for (const h of hookNames) {
  hooks[h] = [{ hooks: [async (input, toolUseId) => { log("hook", { toolUseId, input }); return {}; }] }];
}

const prompt = parallel
  ? `Use the Agent tool twice IN THE SAME MESSAGE (two parallel calls) with subagent_type "counter": one for directory ${work} and one for directory ${work}/sub. Each must count the files in its directory. Then report both counts. Do not count the files yourself.`
  : process.argv[3] === "write" ? `Use the Agent tool twice IN THE SAME MESSAGE (two parallel calls) with subagent_type "counter": one for directory ${work} and one for directory ${work}/sub. Each sub-agent must count the files in its directory and then write the number into a file named count.txt inside that directory using the Write tool. Then report both counts. Do not do the work yourself.`
  : `Use the Agent tool with subagent_type "counter" to count the files in the directory ${work}. Do not count them yourself. Report the number the sub-agent gives you.`;

const env = {
  PATH: process.env.PATH,
  HOME: path.join(path.dirname(work), "home"),
  ANTHROPIC_BASE_URL: "http://192.168.77.11:11434",
  ANTHROPIC_AUTH_TOKEN: "ollama", // dummy; Ollama ignores it
  ANTHROPIC_API_KEY: "",
  ANTHROPIC_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_HAIKU_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_SONNET_MODEL: "qwen3.8:27b",
  ANTHROPIC_DEFAULT_OPUS_MODEL: "qwen3.8:27b",
  CLAUDE_CONFIG_DIR: cfg,
  CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
  DISABLE_TELEMETRY: "1",
  CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS: "1",
};

log("meta", { work, parallel, prompt, configDir: cfg });
let closeInput;
const closed = new Promise((r) => (closeInput = r));
async function* input() {
  yield { type: "user", message: { role: "user", content: prompt }, parent_tool_use_id: null, session_id: "" };
  await closed;
}
let running = 0;
const q = query({
  prompt: input(),
  options: {
    cwd: work,
    env,
    model: "qwen3.8:27b",
    settingSources: [],
    maxTurns: 12,
    includePartialMessages: false,
    forwardSubagentText: true,
    agents: {
      counter: {
        description: "Counts the files in a directory and reports the number.",
        prompt: process.argv[3] === "write" ? "You count files. Use the Bash tool to run `ls -1 <dir> | wc -l` on the directory you are given, then use the Write tool to write the number to <dir>/count.txt, then reply with just the number." : "You count files. Use the Bash tool to run `ls -1 <dir> | wc -l` (or the Glob tool) on the directory you are given, then reply with just the number.",
        tools: ["Bash", "Glob", "Write"],
        model: "inherit",
      },
    },
    allowedTools: [],
    hooks,
    canUseTool: async (toolName, input, opts) => {
      log("canUseTool", { toolName, input, opts: { toolUseID: opts?.toolUseID, agentID: opts?.agentID, suggestions: opts?.suggestions, decisionReason: opts?.decisionReason } });
      if (toolName === "Write" && String(input?.file_path || "").includes("/sub/")) {
        return { behavior: "deny", message: "Denied by prototype policy: writes under sub/ are not allowed." };
      }
      return { behavior: "allow", updatedInput: input };
    },
    stderr: (s) => log("stderr", s),
  },
});
const timer = setTimeout(() => { log("meta", "timeout, interrupting"); q.interrupt().catch(() => {}); }, 300000);
try {
  for await (const m of q) {
    log("message", m);
    if (m.type === "system" && m.subtype === "task_started") running++;
    if (m.type === "system" && m.subtype === "task_notification") running--;
    if (m.type === "result" && running <= 0) setTimeout(() => closeInput(), 3000);
  }
} catch (e) {
  log("error", String(e?.stack || e));
}
clearTimeout(timer);
log("meta", "done");
