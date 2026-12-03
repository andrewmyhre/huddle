// Summarises the requests the fake API recorded: for each /v1/messages
// request, the size of the system prompt and of the tool definitions as the
// CLI sent them, and the tool names. Tokens are estimated from characters
// (see README.md); no tokenizer runs.
// Works on a run's requests.jsonl and on recorded-requests.jsonl, the two
// requests (default and coder) the IMM-2883 numbers came from.
// Usage: node summarize.mjs <requests.jsonl>

import { readFileSync } from 'node:fs';

const [, , file] = process.argv;
const rows = readFileSync(file, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l));
for (const r of rows) {
  if (r.path.split('?')[0] !== '/v1/messages' || r.method !== 'POST') continue;
  const b = r.body;
  const system = typeof b.system === 'string' ? b.system : JSON.stringify(b.system ?? '');
  const systemText = Array.isArray(b.system) ? b.system.map((x) => x.text ?? '').join('\n') : system;
  const tools = b.tools ?? [];
  const toolsJson = JSON.stringify(tools);
  console.log(
    JSON.stringify({
      case: r.case,
      kind: r.kind,
      model: b.model,
      stream: b.stream === true,
      system_chars: systemText.length,
      tools: tools.length,
      tool_chars: toolsJson.length,
      messages_chars: JSON.stringify(b.messages ?? []).length,
      names: tools.map((t) => t.name),
    }),
  );
}
