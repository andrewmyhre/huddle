// A fake Anthropic Messages API for the IMM-2224 probe. Loopback only.
//
// It logs every request (method, path, headers less the key, body) as one
// JSON line to LOG, and answers:
//   - POST /v1/messages whose last user turn carries a tool_result: a text
//     reply with stop_reason end_turn (the turn is over);
//   - POST /v1/messages whose last user turn contains PROMPT_MARKER (the
//     probe's own turn) or the CLI's structured-output reminder: in MODE "call", a tool_use of the structured-output tool,
//     named as the request's tools list names it, with REPLY as input; in
//     MODE "nocall", a plain text reply, never the tool;
//   - any other POST /v1/messages (a title, a side query): a short text reply;
//   - POST /v1/messages/count_tokens: {"input_tokens": 10};
//   - anything else: 404 with an Anthropic-shaped error body.
// Streaming requests get SSE, others a JSON message.
//
// Usage: node fake-api.mjs <port> <log-file> <mode: call|nocall>
// It prints "listening <port>" once bound.

import { appendFileSync } from 'node:fs';
import { createServer } from 'node:http';

const [, , portArg, LOG, MODE = 'call'] = process.argv;
if (!portArg || !LOG) {
  process.stderr.write('usage: node fake-api.mjs <port> <log-file> <call|nocall>\n');
  process.exit(2);
}
export const PROMPT_MARKER = 'IMM2224-PROBE';
// The reminder the CLI sends (measured on CLI 2.1.322) when a structured
// turn ends without the tool: it is the same turn, so it is answered the same way.
const ENFORCE_MARKER = '[structured-output-enforce]';
const REPLY = { answer: 'kumquat' };
let seq = 0;

function log(entry) {
  appendFileSync(LOG, JSON.stringify(entry) + '\n');
}

function lastUserHasToolResult(body) {
  const msgs = Array.isArray(body.messages) ? body.messages : [];
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i];
    if (m.role !== 'user') continue;
    return Array.isArray(m.content) && m.content.some((b) => b && b.type === 'tool_result');
  }
  return false;
}

function lastUserText(body) {
  const msgs = Array.isArray(body.messages) ? body.messages : [];
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i];
    if (m.role !== 'user') continue;
    if (typeof m.content === 'string') return m.content;
    if (Array.isArray(m.content)) return m.content.map((b) => (b && typeof b.text === 'string' ? b.text : '')).join('\n');
    return '';
  }
  return '';
}

function structuredToolName(body) {
  const tools = Array.isArray(body.tools) ? body.tools : [];
  const t = tools.find((x) => x && typeof x.name === 'string' && /structured/i.test(x.name));
  return t ? t.name : undefined;
}

function message(model, content, stopReason) {
  return {
    id: `msg_probe_${++seq}`,
    type: 'message',
    role: 'assistant',
    model: model || 'claude-probe',
    content,
    stop_reason: stopReason,
    stop_sequence: null,
    usage: { input_tokens: 10, output_tokens: 5, cache_creation_input_tokens: 0, cache_read_input_tokens: 0 },
  };
}

function sse(res, msg) {
  res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache', 'request-id': `req_probe_${seq}` });
  const send = (event, data) => res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
  send('message_start', { type: 'message_start', message: { ...msg, content: [], stop_reason: null, usage: { ...msg.usage, output_tokens: 1 } } });
  msg.content.forEach((block, index) => {
    if (block.type === 'text') {
      send('content_block_start', { type: 'content_block_start', index, content_block: { type: 'text', text: '' } });
      send('content_block_delta', { type: 'content_block_delta', index, delta: { type: 'text_delta', text: block.text } });
    } else {
      send('content_block_start', { type: 'content_block_start', index, content_block: { type: 'tool_use', id: block.id, name: block.name, input: {} } });
      send('content_block_delta', { type: 'content_block_delta', index, delta: { type: 'input_json_delta', partial_json: JSON.stringify(block.input) } });
    }
    send('content_block_stop', { type: 'content_block_stop', index });
  });
  send('message_delta', { type: 'message_delta', delta: { stop_reason: msg.stop_reason, stop_sequence: null }, usage: { output_tokens: msg.usage.output_tokens } });
  send('message_stop', { type: 'message_stop' });
  res.end();
}

function reply(res, body, msg) {
  if (body.stream) return sse(res, msg);
  res.writeHead(200, { 'content-type': 'application/json', 'request-id': `req_probe_${seq}` });
  res.end(JSON.stringify(msg));
}

const server = createServer((req, res) => {
  const chunks = [];
  req.on('data', (c) => chunks.push(c));
  req.on('end', () => {
    const raw = Buffer.concat(chunks).toString('utf8');
    let body = {};
    try {
      body = raw ? JSON.parse(raw) : {};
    } catch {
      body = { unparsed: raw.slice(0, 2000) };
    }
    const headers = { ...req.headers };
    for (const h of ['x-api-key', 'authorization']) if (headers[h]) headers[h] = `[${String(headers[h]).length} chars]`;
    const path = (req.url || '').split('?')[0];
    let kind;
    let msg;
    if (req.method === 'POST' && path === '/v1/messages/count_tokens') {
      kind = 'count_tokens';
    } else if (req.method === 'POST' && path === '/v1/messages') {
      const model = body.model;
      if (lastUserHasToolResult(body)) {
        kind = 'after_tool_result';
        msg = message(model, [{ type: 'text', text: 'Done.' }], 'end_turn');
      } else if (lastUserText(body).includes(PROMPT_MARKER) || lastUserText(body).includes(ENFORCE_MARKER)) {
        const name = structuredToolName(body);
        const again = lastUserText(body).includes(ENFORCE_MARKER) ? '_after_reminder' : '';
        if (MODE === 'call') {
          kind = 'main_turn_call' + again;
          msg = message(model, [{ type: 'tool_use', id: `toolu_probe_${seq + 1}`, name: name || 'StructuredOutput', input: REPLY }], 'tool_use');
        } else {
          kind = 'main_turn_nocall' + again;
          msg = message(model, [{ type: 'text', text: 'The answer is kumquat.' }], 'end_turn');
        }
      } else {
        kind = 'side_request';
        msg = message(model, [{ type: 'text', text: 'Probe title' }], 'end_turn');
      }
    } else {
      kind = 'other';
    }
    log({ at: new Date().toISOString(), kind, method: req.method, path: req.url, headers, body });
    if (kind === 'count_tokens') {
      res.writeHead(200, { 'content-type': 'application/json' });
      return res.end(JSON.stringify({ input_tokens: 10 }));
    }
    if (kind === 'other') {
      res.writeHead(404, { 'content-type': 'application/json' });
      return res.end(JSON.stringify({ type: 'error', error: { type: 'not_found_error', message: 'probe: not served' } }));
    }
    reply(res, body, msg);
  });
});

server.listen(Number(portArg), '127.0.0.1', () => {
  process.stdout.write(`listening ${server.address().port}\n`);
});
