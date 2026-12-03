// What a published docs file must never contain (IMM-2806). build-docs.mjs
// runs it over every file it writes and fails the image build on a hit;
// buildDocs.test.ts runs it over the real filtered spec with positive
// controls. The namespace names come from docs-audit-names.json, which the Go
// test TestDocsAuditNamesMatchTheFloor pins to egress.Floor() and
// egress.FloorPrefixes(), so the list cannot drift from the source of truth.
import names from './docs-audit-names.json' with { type: 'json' };

const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
// "registry" is also an ordinary word, so a name in `generic` counts only
// beside another floor name, as in the list "ingress-nginx, registry, woodpecker".
const specific = names.floor.filter((n) => !names.generic.includes(n));

/** @type {Record<string, RegExp>} */
export const PATTERNS = {
	'a private IPv4 address': /(?:^|[^0-9.])(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})(?:$|[^0-9])/,
	'a cluster-internal DNS name': /\.svc(?:\.cluster\.local)?\b|\.cluster\.local\b/,
	'a token or key shape': /ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{10,}|xox[abp]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{15,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----/,
	'an internal issue id': /\bIMM-\d+/,
	'the operator domain': /immutablesoftware/i,
	'a floor namespace': new RegExp(`(?<![\\w-])(?:${specific.map(escape).join('|')})(?![\\w-])`),
	// The prefixes are in the floor as prefixes: "proj-" is a namespace family, and
	// "huddle" is the product's name too, so only its namespace spellings count
	// (huddle-go-dev, -prod, -agents, -test, huddle-1812), not "huddle-go" itself.
	'a floor namespace prefix': /(?<![\w-])proj-[a-z0-9<{]|(?<![\w/-])huddle-(?:go-)?(?:dev|prod|agents|test|\d+)\b/,
	'the hidden label': /huddle-go\/hidden/,
	'an operator setting': /HUDDLE_RUNTIME_/,
	'a secrets namespace or proxy': /cilium-secrets|sealed-secrets/
};

/** Two or more floor names close together: the floor list, however it is worded. */
const nearby = new RegExp(`(?<![\\w-])(?:${names.floor.map(escape).join('|')})(?![\\w-])[^\\n]{0,40}(?<![\\w-])(?:${names.floor.map(escape).join('|')})(?![\\w-])`);

/** One line per forbidden thing found in text.
 * @param {string} name @param {string} text @returns {string[]} */
export function auditText(name, text) {
	const bad = [];
	for (const [what, re] of Object.entries(PATTERNS)) {
		const m = re.exec(text);
		if (m) bad.push(`${name}: contains ${what}: ${m[0].trim().slice(0, 60)}`);
	}
	const m = nearby.exec(text);
	if (m) bad.push(`${name}: contains the namespace floor list: ${m[0].slice(0, 60)}`);
	return bad;
}
