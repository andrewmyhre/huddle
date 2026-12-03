/**
 * The one-line summary of a tool call (IMM-2681): a verb and a target, such as
 * "Ran" and the command. Pure; the row shows the target in monospace.
 */
export type ToolSummary = { verb: string; target: string };

/** The input keys that name a call's target, by tool. */
const TARGET_KEYS: Record<string, { verb: string; keys: string[] }> = {
	Bash: { verb: 'Ran', keys: ['command'] },
	Read: { verb: 'Read', keys: ['file_path', 'path'] },
	Edit: { verb: 'Edited', keys: ['file_path', 'path'] },
	MultiEdit: { verb: 'Edited', keys: ['file_path', 'path'] },
	NotebookEdit: { verb: 'Edited', keys: ['notebook_path', 'file_path'] },
	Write: { verb: 'Wrote', keys: ['file_path', 'path'] },
	Grep: { verb: 'Grep', keys: ['pattern'] },
	Glob: { verb: 'Glob', keys: ['pattern'] },
	WebFetch: { verb: 'WebFetch', keys: ['url'] }
};

function oneLine(s: string): string {
	return s.replace(/\s+/g, ' ').trim();
}

/** The input as an object when it is whole JSON; null for anything else, a cut-off summary included. */
function parseInput(...texts: string[]): Record<string, unknown> | null {
	for (const t of texts) {
		if (!t) continue;
		try {
			const v: unknown = JSON.parse(t);
			if (v && typeof v === 'object' && !Array.isArray(v)) return v as Record<string, unknown>;
		} catch {
			// Not whole JSON: the next text, then the cut-off scan below.
		}
	}
	return null;
}

/** A string value for a key out of JSON that was cut short, so JSON.parse cannot read it. */
function scanKey(text: string, key: string): string {
	const m = new RegExp(`"${key}"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)`).exec(text);
	if (!m) return '';
	try {
		return JSON.parse(`"${m[1]}"`) as string;
	} catch {
		return m[1].replace(/\\n/g, ' ').replace(/\\"/g, '"');
	}
}

function firstString(o: Record<string, unknown>): string {
	for (const v of Object.values(o)) if (typeof v === 'string' && v.trim() !== '') return v;
	return '';
}

/** `mcp__server__tool` as `server: tool`; null for any other name. */
export function mcpLabel(name: string): string | null {
	const m = /^mcp__(.+?)__(.+)$/.exec(name);
	return m ? `${m[1]}: ${m[2]}` : null;
}

/**
 * What a call reads as: Bash "Ran <command>", Read, Edit and Write the path,
 * Grep and Glob the pattern, WebFetch the url, an MCP tool "server: tool" and
 * any other "<Tool> <first string argument>". `inputJson` is the whole input;
 * `summary` the harness's cut-off copy, used when the whole one is absent or cut.
 */
function summarizeUnsafe(name: string, inputJson: string, summary = ''): ToolSummary {
	const obj = parseInput(inputJson, summary);
	const scan = (keys: string[]) => keys.map((k) => scanKey(inputJson, k) || scanKey(summary, k)).find(Boolean) ?? '';
	// Own keys only: a tool named `constructor` or `__proto__` must not find Object.prototype's members.
	const known = Object.hasOwn(TARGET_KEYS, name) ? TARGET_KEYS[name] : undefined;
	if (known) {
		const target = (obj && known.keys.map((k) => obj[k]).find((v): v is string => typeof v === 'string' && v !== '')) || scan(known.keys);
		// A Bash input that is not JSON at all is the command itself.
		const raw = !obj && !target && name === 'Bash' && !summary.trimStart().startsWith('{') ? summary : '';
		return { verb: known.verb, target: oneLine(target || raw) };
	}
	const verb = mcpLabel(name) ?? (name || 'tool');
	const target = obj ? firstString(obj) : scan(['command', 'path', 'file_path', 'url', 'pattern', 'query']) || (summary.trimStart().startsWith('{') ? '' : summary);
	return { verb, target: oneLine(target) };
}

/** summarizeUnsafe that never throws: a summary is decoration, so any error leaves the call with its name and no target. */
export function summarizeTool(name: string, inputJson: string, summary = ''): ToolSummary {
	try {
		return summarizeUnsafe(name, inputJson, summary);
	} catch {
		return { verb: String(name || 'tool'), target: '' };
	}
}
