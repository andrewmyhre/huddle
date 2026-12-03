import { describe, expect, it } from 'vitest';
import { mcpLabel, summarizeTool } from './toolSummary';

describe('summarizeTool (IMM-2681)', () => {
	it('reads Bash as Ran and the command, on one line', () => {
		expect(summarizeTool('Bash', '{"command":"cd /tmp &&\\n node -e x"}')).toEqual({ verb: 'Ran', target: 'cd /tmp && node -e x' });
	});

	it('reads a Bash command out of a cut-off summary', () => {
		expect(summarizeTool('Bash', '', `{"command":"cd /tmp && node -e 'fetch(`)).toEqual({ verb: 'Ran', target: "cd /tmp && node -e 'fetch(" });
		expect(summarizeTool('Bash', '', '{"command":"ls -la","descr')).toEqual({ verb: 'Ran', target: 'ls -la' });
	});

	it('reads Bash from a plain, non-JSON summary', () => {
		expect(summarizeTool('Bash', '', 'git status').target).toBe('git status');
	});

	it('uses the path for Read, Edit and Write', () => {
		expect(summarizeTool('Read', '{"file_path":"/a/b.ts"}')).toEqual({ verb: 'Read', target: '/a/b.ts' });
		expect(summarizeTool('Edit', '{"file_path":"/a/b.ts","old_string":"x"}')).toEqual({ verb: 'Edited', target: '/a/b.ts' });
		expect(summarizeTool('Write', '{"file_path":"/a/c.ts","content":"x"}')).toEqual({ verb: 'Wrote', target: '/a/c.ts' });
	});

	it('uses the pattern for Grep and Glob and the url for WebFetch', () => {
		expect(summarizeTool('Grep', '{"pattern":"foo.*bar","path":"src"}')).toEqual({ verb: 'Grep', target: 'foo.*bar' });
		expect(summarizeTool('Glob', '{"pattern":"**/*.ts"}')).toEqual({ verb: 'Glob', target: '**/*.ts' });
		expect(summarizeTool('WebFetch', '{"url":"https://x.dev/a","prompt":"p"}')).toEqual({ verb: 'WebFetch', target: 'https://x.dev/a' });
	});

	it('falls back to the tool name and its first string argument', () => {
		expect(summarizeTool('Frobnicate', '{"count":3,"thing":"widget"}')).toEqual({ verb: 'Frobnicate', target: 'widget' });
		expect(summarizeTool('Frobnicate', '')).toEqual({ verb: 'Frobnicate', target: '' });
	});

	it('reads an MCP tool as server: tool', () => {
		expect(summarizeTool('mcp__linear__get_issue', '{"id":"IMM-1"}')).toEqual({ verb: 'linear: get_issue', target: 'IMM-1' });
		expect(mcpLabel('mcp__a__b__c')).toBe('a: b__c');
		expect(mcpLabel('Bash')).toBeNull();
	});

	it.each(['constructor', 'toString', 'valueOf', '__proto__', 'hasOwnProperty'])('treats a tool named %s as an unknown tool', (name) => {
		expect(summarizeTool(name, '{"a":"x"}')).toEqual({ verb: name, target: 'x' });
	});

	it('never throws: a summary that cannot be built falls back to the tool name', () => {
		expect(summarizeTool('Mystery', '', null as unknown as string)).toEqual({ verb: 'Mystery', target: '' });
	});
});
