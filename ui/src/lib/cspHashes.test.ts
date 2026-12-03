import { createHash } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import { describe, it, expect } from 'vitest';
import { inlineScripts, scriptHashes } from '../../scripts/csp-hashes.mjs';

const sha = (s: string) => `'sha256-${createHash('sha256').update(s, 'utf8').digest('base64')}'`;

describe('scriptHashes', () => {
	it('hashes the exact bytes of each inline script, whitespace included', () => {
		const body = '\n\t\t{ boot(); }\n\t';
		expect(scriptHashes(`<div><script>${body}</script></div>`)).toEqual([sha(body)]);
		// One changed byte is a different hash: the policy pins the text.
		expect(scriptHashes(`<script>${body} </script>`)).not.toEqual([sha(body)]);
	});

	it('skips scripts with a src, which self covers', () => {
		const html = '<script src="/a.js"></script><script type="module" src="/b.js"></script><script>x()</script>';
		expect(inlineScripts(html)).toEqual(['x()']);
	});

	it('lists several scripts in order and drops duplicates', () => {
		expect(scriptHashes('<script>a</script><script>b</script><script>a</script>')).toEqual([sha('a'), sha('b')]);
	});

	it('finds nothing in a page with no inline script', () => {
		expect(scriptHashes('<p>hi</p>')).toEqual([]);
	});

	const built = existsSync('build/index.html');
	// Skipped, and shown as skipped, when `pnpm build` has not run: a silent pass would look like a check.
	it.skipIf(!built)('matches the built page (needs `pnpm build` first)', () => {
		const html = readFileSync('build/index.html', 'utf8');
		// SvelteKit's bootstrap, and the theme script in app.html (IMM-2710).
		expect(scriptHashes(html)).toHaveLength(2);
	});
});
