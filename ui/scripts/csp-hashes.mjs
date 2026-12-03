// Prints the CSP source expressions for every inline <script> in the built
// index.html, e.g. 'sha256-abc=' 'sha256-def=', so the image build can put
// them in the Content-Security-Policy that deploy/ui-nginx.conf sends.
//
// SvelteKit's bootstrap script is inline, and its text changes with every
// build (it names the hashed entry files), so the hash cannot be written in
// the nginx config by hand. The Dockerfile runs this against ui/build and
// substitutes the output for @SCRIPT_HASHES@ in deploy/ui-security-headers.conf.
//
//   node scripts/csp-hashes.mjs build/index.html
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

/**
 * The inline script bodies in an HTML document: <script> elements with no
 * src. A script with a src is covered by 'self', so it needs no hash.
 * @param {string} html
 * @returns {string[]}
 */
export function inlineScripts(html) {
	const out = [];
	for (const m of html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
		if (!/\bsrc\s*=/i.test(m[1])) out.push(m[2]);
	}
	return out;
}

/**
 * CSP hash sources for the inline scripts, in document order, de-duplicated.
 * The hash covers the exact bytes between the tags, whitespace included.
 * @param {string} html
 * @returns {string[]}
 */
export function scriptHashes(html) {
	const hashes = inlineScripts(html).map(
		(body) => `'sha256-${createHash('sha256').update(body, 'utf8').digest('base64')}'`
	);
	return [...new Set(hashes)];
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	const file = process.argv[2];
	if (!file) {
		console.error('usage: node scripts/csp-hashes.mjs <index.html>');
		process.exit(2);
	}
	const hashes = scriptHashes(readFileSync(file, 'utf8'));
	if (hashes.length === 0) {
		// An app with no inline bootstrap would mean the build changed shape;
		// fail the image build rather than ship a policy nobody has checked.
		console.error(`csp-hashes: no inline <script> in ${file}`);
		process.exit(1);
	}
	console.log(hashes.join(' '));
}
