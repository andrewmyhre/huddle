// IMM-2409: ToolStarted.input_json and ToolFinished.output.
import { describe, it, expect } from 'vitest';
import { MAX_TOOL_IO_BYTES, Mapper, toolResultText, type MapperOptions } from './mapper.js';
import { secretValues } from './env.js';
import { countedTurnIds } from './cliStamp.js';
import type { AgentEvent, ToolFinished, ToolStarted } from './gen/huddle/harness/v1/harness_pb.js';

function makeMapper(opts: Partial<MapperOptions> = {}): Mapper {
  const m = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds(), ...opts });
  m.message({ type: 'system', subtype: 'init', session_id: 's' });
  return m;
}
const use = (id: string, input: unknown) => ({
  type: 'assistant',
  parent_tool_use_id: null,
  message: { content: [{ type: 'tool_use', id, name: 'Bash', input }] },
});
const result = (id: string, content: unknown, is_error = false) => ({
  type: 'user',
  message: { content: [{ type: 'tool_result', tool_use_id: id, is_error, content }] },
});
function started(events: AgentEvent[]): ToolStarted {
  const e = events.find((x) => x.kind.case === 'toolStarted');
  if (!e) throw new Error('no toolStarted');
  return e.kind.value as ToolStarted;
}
function finished(events: AgentEvent[]): ToolFinished {
  const e = events.find((x) => x.kind.case === 'toolFinished');
  if (!e) throw new Error('no toolFinished');
  return e.kind.value as ToolFinished;
}

describe('tool input', () => {
  it('carries the whole input as JSON', () => {
    const t = started(makeMapper().message(use('c1', { command: 'ls', n: 2 })));
    expect(t.inputJson).toBe('{"command":"ls","n":2}');
    expect(t.inputTruncated).toBe(false);
  });

  it('cuts at exactly the cap and flags it', () => {
    const input = { d: 'x'.repeat(MAX_TOOL_IO_BYTES + 100) };
    const t = started(makeMapper().message(use('c1', input)));
    expect(t.inputTruncated).toBe(true);
    expect(Buffer.byteLength(t.inputJson, 'utf8')).toBe(MAX_TOOL_IO_BYTES);
    // One byte under the cap is whole.
    const exact = '{"d":"' + 'x'.repeat(MAX_TOOL_IO_BYTES - 8) + '"}';
    expect(Buffer.byteLength(exact, 'utf8')).toBe(MAX_TOOL_IO_BYTES);
    const u = started(makeMapper().message(use('c2', JSON.parse(exact))));
    expect(u.inputTruncated).toBe(false);
    expect(u.inputJson).toBe(exact);
  });

  it('redacts secrets, also a JSON-escaped one, and before the cut', () => {
    const m = makeMapper({ secrets: ['sk-live-abc', 'pa"ss'] });
    const t = started(m.message(use('c1', { a: 'key sk-live-abc', b: 'pa"ss', pad: 'y'.repeat(MAX_TOOL_IO_BYTES) })));
    expect(t.inputJson).not.toContain('sk-live-abc');
    expect(t.inputJson).not.toContain('pa\\"ss');
    expect(t.inputJson).toContain('"a":"key [redacted]"');
    expect(t.inputJson).toContain('"b":"[redacted]"');
    // A secret that starts inside the window and ends past it is never half kept.
    const edge = 'z'.repeat(MAX_TOOL_IO_BYTES - 20) + 'sk-live-abc';
    const u = started(makeMapper({ secrets: ['sk-live-abc'] }).message(use('c2', { e: edge })));
    expect(u.inputJson).not.toContain('sk-live');
  });
});

describe('tool input summary', () => {
  it('is redacted like input_json, also across the 500 character cut', () => {
    const m = makeMapper({ secrets: ['sk-live-abc'] });
    const t = started(m.message(use('c1', { a: 'key sk-live-abc' })));
    expect(t.inputSummary).toBe('{"a":"key [redacted]"}');
    const edge = started(makeMapper({ secrets: ['sk-live-abc'] }).message(use('c2', { e: 'z'.repeat(485) + 'sk-live-abc' })));
    expect(edge.inputSummary.length).toBeLessThanOrEqual(500);
    expect(edge.inputSummary).not.toContain('sk-live');
    expect(edge.inputSummary.endsWith('...')).toBe(true);
  });
});

describe('a non-Anthropic credential from the env', () => {
  it('is redacted in input_json, input_summary and output', () => {
    const secrets = secretValues({ HUDDLE_HUB_TOKEN: 'hub-token-0123456789', GITHUB_PAT: 'ghp_0123456789abcdef', DB_PASSWORD: 'p4ssw0rd-long-enough' });
    const m = makeMapper({ secrets });
    const s = started(m.message(use('c1', { command: 'echo $GITHUB_PAT; PGPASSWORD=p4ssw0rd-long-enough psql' })));
    expect(s.inputJson).not.toContain('ghp_');
    expect(s.inputJson).not.toContain('p4ssw0rd');
    expect(s.inputSummary).not.toContain('ghp_');
    expect(s.inputSummary).not.toContain('p4ssw0rd');
    expect(s.inputJson).toContain('[redacted]');
    m.message(use('c2', {}));
    const f = finished(m.message(result('c2', [{ type: 'text', text: 'GITHUB_PAT=ghp_0123456789abcdef\nDB_PASSWORD=p4ssw0rd-long-enough' }])));
    expect(f.output).toBe('GITHUB_PAT=[redacted]\nDB_PASSWORD=[redacted]');
  });
});

describe('a project secret from the env (IMM-2461)', () => {
  it('is redacted in input_json, input_summary and output though its name looks like no credential', () => {
    const url = 'http://tv.media.svc:8989/k/7f3a9c41e2';
    const secrets = secretValues({ HUDDLE_HUB_TOKEN: 'hub-token-0123456789', TV_URL: url, HUDDLE_SECRET_NAMES: 'TV_URL' });
    const m = makeMapper({ secrets });
    const s = started(m.message(use('c1', { command: 'curl ' + url + '/api/v3/series' })));
    expect(s.inputJson).not.toContain('tv.media');
    expect(s.inputSummary).not.toContain('tv.media');
    expect(s.inputJson).toContain('[redacted]');
    m.message(use('c2', {}));
    const f = finished(m.message(result('c2', [{ type: 'text', text: 'TV_URL=' + url }])));
    expect(f.output).toBe('TV_URL=[redacted]');
  });
});

describe('tool output', () => {
  const withTool = (m: Mapper, content: unknown, isError = false) => {
    m.message(use('c1', {}));
    return finished(m.message(result('c1', content, isError)));
  };

  it('takes a string result as is', () => {
    const f = withTool(makeMapper(), 'hello');
    expect(f.output).toBe('hello');
    expect(f.outputTruncated).toBe(false);
  });

  it('joins text blocks and summarises the others', () => {
    const f = withTool(makeMapper(), [
      { type: 'text', text: 'one' },
      { type: 'image', source: {} },
      { type: 'text', text: 'two' },
    ]);
    expect(f.output).toBe('one\n[image]\ntwo');
  });

  it('is empty for no content, and keeps the status', () => {
    const f = withTool(makeMapper(), undefined, true);
    expect(f.output).toBe('');
    expect(f.status).toBe(3);
  });

  it('cuts at the cap by bytes, not characters', () => {
    const f = withTool(makeMapper(), 'é'.repeat(MAX_TOOL_IO_BYTES));
    expect(f.outputTruncated).toBe(true);
    expect(Buffer.byteLength(f.output, 'utf8')).toBe(MAX_TOOL_IO_BYTES);
    const g = withTool(makeMapper(), 'a'.repeat(MAX_TOOL_IO_BYTES));
    expect(g.outputTruncated).toBe(false);
    expect(g.output.length).toBe(MAX_TOOL_IO_BYTES);
  });

  it('redacts secrets before cutting', () => {
    const m = makeMapper({ secrets: ['topsecret'] });
    const f = withTool(m, 'out topsecret ' + 'q'.repeat(MAX_TOOL_IO_BYTES));
    expect(f.output.startsWith('out [redacted] ')).toBe(true);
    const edge = withTool(makeMapper({ secrets: ['topsecret'] }), 'z'.repeat(MAX_TOOL_IO_BYTES - 4) + 'topsecret');
    expect(edge.output).not.toContain('topsec');
  });

  it('a denied tool carries no output', () => {
    const m = makeMapper();
    m.message(use('c1', {}));
    expect(finished(m.denied('c1', 'no')).output).toBe('');
  });
});

describe('toolResultText', () => {
  it('ignores malformed blocks', () => {
    expect(toolResultText([null, 3, { type: '' }, { type: 'text', text: 'a' }])).toBe('a');
    expect(toolResultText(5)).toBe('');
  });
});
