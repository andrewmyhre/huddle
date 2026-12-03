// Builds the public agent docs (IMM-2806) into <out>/docs/: llms.txt, each
// curated page as raw markdown and as rendered HTML, an index page, one
// stylesheet and the OpenAPI JSON. The set is listed in docs/public/manifest.json;
// nothing else in the repository is published. It runs in the image build
// (deploy/ui.Dockerfile) after `vite build`, so the docs match the deployed
// version and nothing reads the repository at runtime.
//
//   node scripts/build-docs.mjs [repoRoot] [outDir]     (defaults: .. and build)
//
// Links between published pages are rewritten to point at each other (.md in
// the markdown, .html in the HTML). A relative link to anything not published
// is reduced to its label, so no page points at a path that 404s.
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { Marked } from 'marked';
import { auditText } from './docs-audit.mjs';

export const DOCS_PREFIX = '/docs';

/** @param {string} s */
export function escapeHtml(s) {
	return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/**
 * Removes what only the maintainers can use from a published copy: internal
 * issue ids and migration numbers. The sources keep them; this runs in the
 * build.
 * @param {string} text
 */
export function stripInternal(text) {
	return (
		text
			// A list line that only points at an unpublished page of migration notes.
			.replace(/^- \[Breaking changes\].*\n/gm, '')
			// "**Changed in IMM-n:** a plain string..." keeps the sentence.
			.replace(/\*\*Changed in IMM-\d+:\*\*\s*/g, '')
			.replace(/^(#+ .*?) in IMM-\d+/gm, '$1')
			.replace(/\bmigrations? 0000\d\d\b/gi, 'a migration')
			// An id that dates a server: say older or current instead.
			.replace(/\ba server (?:older than|before|that predates) IMM-\d+/g, 'an older server')
			.replace(/\ba server (?:with|that has) IMM-\d+/g, 'a current server')
			.replace(/\bstored before IMM-\d+/g, 'stored by an older server')
			// "since IMM-n" is dropped with its lead-in.
			.replace(/^Since IMM-\d+ /gm, '')
			.replace(/\s*\b[sS]ince IMM-\d+/g, '')
			// An id as the subject of a parenthesised clause: keep the clause.
			.replace(/\(IMM-\d+ (removed [^)]*)\)/g, '($1)')
			// Parentheticals holding only ids, or ids at their edges.
			.replace(/\s*\(\s*IMM-\d+(?:\s*(?:,|;|and)\s*IMM-\d+)*\s*\)/g, '')
			.replace(/\(IMM-\d+[,;]\s*/g, '(')
			.replace(/,\s*IMM-\d+\)/g, ')')
	);
}

/** What stripInternal leaves in the spec's descriptions: an id that opens one
 * ("IMM-n. Absent when 0"), and any other bare id, removed with its spacing. */
function stripSpecIds(text) {
	return text
		.replace(/, as IMM-\d+ records rollout/, '')
		.replace(/^IMM-\d+[.:]\s*/, '')
		.replace(/,\s*IMM-\d+\b/g, '')
		.replace(/\s*\bIMM-\d+\b/g, '')
		.replace(/\(\s*\)/g, '')
		.replace(/ {2,}/g, ' ')
		.replace(/\s+([.,;:)])/g, '$1');
}

/** Paths the public spec leaves out: the install's admin routes, and the two
 * that describe the cluster (Kubernetes access, egress discovery). */
const hiddenPath = (p) => p.startsWith('/api/v1/admin/') || p.endsWith('/kube-access') || p.endsWith('/kubernetes') || p.includes('/egress/discovered');

/**
 * The OpenAPI document as published: no admin path, no kube-access or kubernetes grants, no egress
 * discovery; egress operations keep their summary only (their descriptions
 * name the cluster's namespaces and the operator's settings); schemas no kept
 * path reaches are dropped; internal issue ids are stripped from every
 * description.
 * @param {any} spec
 */
export function filterSpec(spec) {
	const out = structuredClone(spec);
	out.paths ??= {};
	for (const p of Object.keys(out.paths)) if (hiddenPath(p)) delete out.paths[p];
	for (const [p, item] of Object.entries(out.paths)) {
		if (!p.includes('/egress')) continue;
		for (const op of Object.values(item)) {
			if (op && typeof op === 'object' && 'description' in op) {
				if (op.summary) op.description = op.summary;
				else delete op.description;
			}
		}
	}
	// Keep the schemas a remaining path reaches, through other schemas.
	const refs = (v, acc) => {
		if (Array.isArray(v)) v.forEach((x) => refs(x, acc));
		else if (v && typeof v === 'object') {
			for (const [k, x] of Object.entries(v)) {
				if (k === '$ref' && typeof x === 'string') acc.add(x);
				else refs(x, acc);
			}
		}
		return acc;
	};
	const schemas = out.components?.schemas ?? {};
	const keep = new Set();
	let todo = [...refs(out.paths, new Set())];
	while (todo.length) {
		const ref = todo.pop();
		const name = ref.replace('#/components/schemas/', '');
		if (!ref.startsWith('#/components/schemas/') || keep.has(name) || !schemas[name]) continue;
		keep.add(name);
		todo.push(...refs(schemas[name], new Set()));
	}
	if (out.components?.schemas) {
		for (const n of Object.keys(schemas)) if (!keep.has(n)) delete schemas[n];
	}
	const scrub = (v) => {
		if (Array.isArray(v)) return v.map(scrub);
		if (v && typeof v === 'object') {
			return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, typeof x === 'string' && (k === 'description' || k === 'summary') ? stripSpecIds(stripInternal(x)) : scrub(x)]));
		}
		return v;
	};
	return scrub(out);
}

/**
 * Rewrites the relative links of one page. Fenced code is left alone.
 * @param {string} md the page's markdown
 * @param {{ slug: string, source: string }} page
 * @param {Map<string, string>} bySource repo-relative source path to slug
 * @param {'md' | 'html'} ext what a link to a published page ends in
 */
export function rewriteLinks(md, page, bySource, ext) {
	let fence = null;
	const out = md.split('\n').map((line) => {
		const f = /^\s*(```+|~~~+)/.exec(line);
		if (f) {
			if (fence === null) fence = f[1][0];
			else if (f[1][0] === fence) fence = null;
			return line;
		}
		if (fence !== null) return line;
		return line.replace(/(!?)\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g, (all, bang, label, target) => {
			if (/^[a-z][a-z0-9+.-]*:/i.test(target) || target.startsWith('#') || target.startsWith('/')) return all;
			const [file, hash] = target.split('#');
			const resolved = path.posix.normalize(path.posix.join(path.posix.dirname(page.source), file));
			const slug = bySource.get(resolved);
			if (slug === undefined || bang) return label;
			let rel = path.posix.relative(path.posix.dirname(page.slug + '.x'), slug + '.' + ext);
			if (!rel.startsWith('.')) rel = './' + rel;
			return `[${label}](${rel}${hash ? '#' + hash : ''})`;
		});
	});
	return out.join('\n');
}

/** GitHub-style heading ids, so `#section` links in the sources keep working. */
function headingIds() {
	const seen = new Map();
	return (text) => {
		let id = text
			.toLowerCase()
			.replace(/<[^>]*>/g, '')
			.replace(/&[a-z]+;/g, '')
			.replace(/[^\p{L}\p{N} _-]/gu, '')
			.trim()
			.replace(/ /g, '-');
		const n = seen.get(id) ?? 0;
		seen.set(id, n + 1);
		return n === 0 ? id : `${id}-${n}`;
	};
}

/** @param {string} md */
export function renderHtml(md) {
	const idFor = headingIds();
	const marked = new Marked({
		gfm: true,
		renderer: {
			heading({ tokens, depth }) {
				const inner = this.parser.parseInline(tokens);
				return `<h${depth} id="${escapeHtml(idFor(inner))}">${inner}</h${depth}>\n`;
			}
		}
	});
	return /** @type {string} */ (marked.parse(md));
}

/** @param {{ title: string, body: string, slug?: string }} p */
export function pageHtml({ title, body, slug }) {
	const raw = slug ? `<a href="${DOCS_PREFIX}/${escapeHtml(slug)}.md">Markdown</a> · ` : '';
	return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHtml(title)}</title>
<link rel="stylesheet" href="${DOCS_PREFIX}/docs.css">
</head>
<body>
<header><a href="${DOCS_PREFIX}/">Huddle docs</a> · ${raw}<a href="${DOCS_PREFIX}/llms.txt">llms.txt</a> · <a href="${DOCS_PREFIX}/openapi.json">OpenAPI</a></header>
<main>
${body}</main>
</body>
</html>
`;
}

export const CSS = `:root { color-scheme: light dark; --fg: #1b1b1f; --bg: #fff; --mute: #5b5b66; --line: #d6d6de; --code: #f3f3f7; --link: #1a4fd6; }
@media (prefers-color-scheme: dark) { :root { --fg: #e6e6ea; --bg: #131316; --mute: #9a9aa6; --line: #34343c; --code: #1e1e24; --link: #8ab0ff; } }
body { margin: 0; background: var(--bg); color: var(--fg); font: 16px/1.55 system-ui, sans-serif; }
header { padding: 12px 16px; border-bottom: 1px solid var(--line); color: var(--mute); }
main { max-width: 52rem; margin: 0 auto; padding: 8px 16px 64px; }
a { color: var(--link); }
h1, h2, h3 { line-height: 1.25; }
pre, code { background: var(--code); border-radius: 4px; font: 0.9em ui-monospace, monospace; }
code { padding: 0.1em 0.3em; }
pre { padding: 12px; overflow-x: auto; }
pre code { padding: 0; }
table { border-collapse: collapse; display: block; overflow-x: auto; }
th, td { border: 1px solid var(--line); padding: 4px 8px; text-align: left; vertical-align: top; }
blockquote { margin-left: 0; padding-left: 12px; border-left: 3px solid var(--line); color: var(--mute); }
`;

/**
 * @typedef {{ slug: string, title: string, description: string, section: string, source: string }} Page
 * @typedef {{ title: string, summary: string, sections: string[], pages: Page[] }} Manifest
 */

/** The llms.txt index: a title, a summary and one line per page. @param {Manifest} m */
export function llmsTxt(m) {
	const lines = [`# ${m.title}`, '', `> ${m.summary}`, ''];
	for (const section of m.sections) {
		lines.push(`## ${section}`, '');
		for (const p of m.pages.filter((x) => x.section === section)) {
			lines.push(`- [${p.title}](${DOCS_PREFIX}/${p.slug}.md): ${p.description}`);
		}
		if (section === m.sections[m.sections.length - 1]) {
			lines.push(`- [OpenAPI spec](${DOCS_PREFIX}/openapi.json): the full HTTP API as OpenAPI 3.1 JSON.`);
		}
		lines.push('');
	}
	lines.push('Each page is also rendered as HTML at the same path ending in .html.', '');
	return lines.join('\n');
}

/** @param {Manifest} m */
export function indexBody(m) {
	let body = `<h1>${escapeHtml(m.title)} docs</h1>\n<p>${escapeHtml(m.summary)}</p>\n`;
	for (const section of m.sections) {
		body += `<h2>${escapeHtml(section)}</h2>\n<ul>\n`;
		for (const p of m.pages.filter((x) => x.section === section)) {
			body += `<li><a href="${DOCS_PREFIX}/${escapeHtml(p.slug)}.html">${escapeHtml(p.title)}</a>: ${escapeHtml(p.description)}</li>\n`;
		}
		if (section === m.sections[m.sections.length - 1]) {
			body += `<li><a href="${DOCS_PREFIX}/openapi.json">OpenAPI spec</a>: the full HTTP API as OpenAPI 3.1 JSON.</li>\n`;
		}
		body += '</ul>\n';
	}
	return body + `<p>Agents: start from <a href="${DOCS_PREFIX}/llms.txt">llms.txt</a>; every page is plain markdown at its .md path.</p>\n`;
}

/**
 * @param {{ repoRoot: string, outDir: string, openapiPath?: string }} o
 * @returns {Page[]} the pages written
 */
export function buildDocs({ repoRoot, outDir, openapiPath }) {
	/** @type {Manifest} */
	const manifest = JSON.parse(readFileSync(path.join(repoRoot, 'docs/public/manifest.json'), 'utf8'));
	const bySource = new Map(manifest.pages.map((p) => [p.source, p.slug]));
	if (bySource.size !== manifest.pages.length) throw new Error('docs manifest: a source is listed twice');
	if (new Set(manifest.pages.map((p) => p.slug)).size !== manifest.pages.length) {
		throw new Error('docs manifest: a slug is listed twice');
	}
	const docs = path.join(outDir, 'docs');
	rmSync(docs, { recursive: true, force: true }); // nothing from an earlier build stays published
	const bad = [];
	const write = (rel, content) => {
		bad.push(...auditText(rel, content));
		const file = path.join(docs, rel);
		mkdirSync(path.dirname(file), { recursive: true });
		writeFileSync(file, content);
	};
	for (const p of manifest.pages) {
		if (!manifest.sections.includes(p.section)) throw new Error(`docs manifest: ${p.slug} has unknown section ${p.section}`);
		const md = stripInternal(readFileSync(path.join(repoRoot, p.source), 'utf8'));
		write(`${p.slug}.md`, rewriteLinks(md, p, bySource, 'md'));
		const body = renderHtml(rewriteLinks(md, p, bySource, 'html'));
		write(`${p.slug}.html`, pageHtml({ title: p.title, body, slug: p.slug }));
	}
	write('llms.txt', llmsTxt(manifest));
	write('index.html', pageHtml({ title: `${manifest.title} docs`, body: indexBody(manifest) }));
	// A directory of pages answers with a listing, not nginx's 403.
	for (const dir of new Set(manifest.pages.map((p) => path.posix.dirname(p.slug)).filter((d) => d !== '.'))) {
		const here = manifest.pages.filter((p) => path.posix.dirname(p.slug) === dir);
		const items = here.map((p) => `<li><a href="${DOCS_PREFIX}/${escapeHtml(p.slug)}.html">${escapeHtml(p.title)}</a>: ${escapeHtml(p.description)}</li>\n`).join('');
		write(`${dir}/index.html`, pageHtml({ title: `${manifest.title} docs: ${dir}`, body: `<h1>${escapeHtml(dir)}</h1>\n<ul>\n${items}</ul>\n` }));
	}
	write('docs.css', CSS);
	if (openapiPath) write('openapi.json', JSON.stringify(filterSpec(JSON.parse(readFileSync(openapiPath, 'utf8'))), null, 1) + '\n');
	if (bad.length) throw new Error(`public docs audit failed:\n${bad.join('\n')}`);
	return manifest.pages;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	const here = path.dirname(fileURLToPath(import.meta.url));
	const repoRoot = path.resolve(process.argv[2] ?? path.join(here, '..', '..'));
	const outDir = path.resolve(process.argv[3] ?? path.join(here, '..', 'build'));
	const pages = buildDocs({ repoRoot, outDir, openapiPath: path.join(here, '..', 'openapi.json') });
	console.log(`build-docs: ${pages.length} pages, llms.txt and openapi.json in ${path.join(outDir, 'docs')}`);
}
