import { describe, it, expect } from 'vitest';
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { auditText } from '../../scripts/docs-audit.mjs';
import spec from '../../openapi.json';
import { buildDocs, filterSpec, stripInternal, llmsTxt, renderHtml, rewriteLinks, pageHtml, type Manifest } from '../../scripts/build-docs.mjs';

// The public agent docs builder (IMM-2806). The curated set and the audit of
// what it may hold are Go tests at the repository root (docs_public_test.go);
// these pin the build's own behaviour on a small fixture tree.

const bySource = new Map([
	['docs/public/overview.md', 'overview'],
	['client/docs/errors.md', 'client/errors'],
	['client/README.md', 'client']
]);
const overview = { slug: 'overview', source: 'docs/public/overview.md' };
const errors = { slug: 'client/errors', source: 'client/docs/errors.md' };

describe('rewriteLinks', () => {
	it('points a link at a published page at its .md or .html', () => {
		const md = 'See [errors](../../client/docs/errors.md#codes).';
		expect(rewriteLinks(md, overview, bySource, 'md')).toBe('See [errors](./client/errors.md#codes).');
		expect(rewriteLinks(md, overview, bySource, 'html')).toBe('See [errors](./client/errors.html#codes).');
	});

	it('computes the path from the page that holds the link', () => {
		const md = '[home](../README.md) and [overview](../../docs/public/overview.md)';
		expect(rewriteLinks(md, errors, bySource, 'md')).toBe('[home](../client.md) and [overview](../overview.md)');
	});

	it('reduces a link to anything unpublished to its label, and drops images', () => {
		const md = 'Read [the server doc](../docs/sessions.md) or ![diagram](d.png) or [`x`](../../secret/notes.md#a).';
		expect(rewriteLinks(md, overview, bySource, 'md')).toBe('Read the server doc or diagram or `x`.');
	});

	it('turns an image into its alt text even when it points at a published page', () => {
		expect(rewriteLinks('![alt](../../client/docs/errors.md)', overview, bySource, 'md')).toBe('alt');
	});

	it('leaves absolute, anchor-only and root links alone', () => {
		const md = '[a](https://example.com/x) [b](#top) [c](/docs/openapi.json) [d](mailto:x@example.com)';
		expect(rewriteLinks(md, overview, bySource, 'html')).toBe(md);
	});

	it('does not touch fenced code', () => {
		const md = '```\n[errors](../../client/docs/errors.md)\n```\n[errors](../../client/docs/errors.md)';
		const out = rewriteLinks(md, overview, bySource, 'md').split('\n');
		expect(out[1]).toBe('[errors](../../client/docs/errors.md)');
		expect(out[3]).toBe('[errors](./client/errors.md)');
	});
});

describe('renderHtml', () => {
	it('gives headings github-style ids, numbering a repeat, so section links work', () => {
		const html = renderHtml('# Title\n\n## What it is?\n\n## What it is?\n\ntext');
		expect(html).toContain('<h1 id="title">Title</h1>');
		expect(html).toContain('<h2 id="what-it-is">What it is?</h2>');
		expect(html).toContain('<h2 id="what-it-is-1">What it is?</h2>');
	});

	it('renders tables', () => {
		expect(renderHtml('| a | b |\n|---|---|\n| 1 | 2 |')).toContain('<table>');
	});
});

describe('pageHtml', () => {
	it('escapes the title and loads only the same-origin stylesheet, with no script or inline style', () => {
		const html = pageHtml({ title: 'A <b> & "c"', body: '<p>x</p>', slug: 'overview' });
		expect(html).toContain('<title>A &lt;b&gt; &amp; &quot;c&quot;</title>');
		expect(html).toContain('<link rel="stylesheet" href="/docs/docs.css">');
		expect(html).toContain('href="/docs/overview.md"');
		expect(html).not.toMatch(/<script|style=|<style/i);
	});
});

const manifest: Manifest = {
	title: 'Huddle',
	summary: 'A summary.',
	sections: ['Overview', 'Reference'],
	pages: [
		{ slug: 'overview', section: 'Overview', title: 'Overview', description: 'What it is.', source: 'docs/public/overview.md' },
		{ slug: 'client/errors', section: 'Reference', title: 'Errors', description: 'Every error.', source: 'client/docs/errors.md' }
	]
};

describe('llmsTxt', () => {
	it('is one line per page, under its section, ending with the OpenAPI spec', () => {
		const t = llmsTxt(manifest);
		expect(t.startsWith('# Huddle\n\n> A summary.\n')).toBe(true);
		expect(t).toContain('## Overview\n\n- [Overview](/docs/overview.md): What it is.\n');
		expect(t).toContain('## Reference\n\n- [Errors](/docs/client/errors.md): Every error.\n- [OpenAPI spec](/docs/openapi.json)');
		const links = t.split('\n').filter((l) => l.startsWith('- ['));
		expect(links).toHaveLength(3);
	});
});

function fixture(): string {
	const root = mkdtempSync(path.join(tmpdir(), 'build-docs-'));
	const put = (rel: string, content: string) => {
		mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
		writeFileSync(path.join(root, rel), content);
	};
	put('docs/public/manifest.json', JSON.stringify(manifest));
	put('docs/public/overview.md', '# Overview\n\nSee [errors](../../client/docs/errors.md) and [sessions](../sessions.md).\n');
	put('client/docs/errors.md', '# Errors\n\nBack to [overview](../../docs/public/overview.md).\n');
	put('docs/sessions.md', '# NOT PUBLISHED\n');
	put('openapi.json', '{"openapi":"3.1.0"}');
	return root;
}

describe('buildDocs', () => {
	it('writes llms.txt, each page as .md and .html, an index, the stylesheet and the spec, and nothing unlisted', () => {
		const root = fixture();
		const out = path.join(root, 'build');
		const pages = buildDocs({ repoRoot: root, outDir: out, openapiPath: path.join(root, 'openapi.json') });
		expect(pages).toHaveLength(2);
		for (const f of ['llms.txt', 'index.html', 'docs.css', 'openapi.json', 'overview.md', 'overview.html', 'client/errors.md', 'client/errors.html']) {
			expect(existsSync(path.join(out, 'docs', f)), f).toBe(true);
		}
		expect(existsSync(path.join(out, 'docs', 'sessions.md'))).toBe(false);
		const md = readFileSync(path.join(out, 'docs/overview.md'), 'utf8');
		expect(md).toContain('[errors](./client/errors.md)');
		expect(md).toContain('and sessions.'); // the unpublished link is only its label
		expect(readFileSync(path.join(out, 'docs/client/errors.html'), 'utf8')).toContain('href="../overview.html"');
		expect(readFileSync(path.join(out, 'docs/index.html'), 'utf8')).toContain('href="/docs/overview.html"');
	});

	it('refuses a manifest that lists a slug or a source twice, or a page with an unknown section', () => {
		const dup = fixture();
		const m = { ...manifest, pages: [manifest.pages[0], { ...manifest.pages[1], slug: 'overview' }] };
		writeFileSync(path.join(dup, 'docs/public/manifest.json'), JSON.stringify(m));
		expect(() => buildDocs({ repoRoot: dup, outDir: path.join(dup, 'b') })).toThrow(/twice/);
		const sec = fixture();
		const bad = { ...manifest, pages: [{ ...manifest.pages[0], section: 'Nope' }] };
		writeFileSync(path.join(sec, 'docs/public/manifest.json'), JSON.stringify(bad));
		expect(() => buildDocs({ repoRoot: sec, outDir: path.join(sec, 'b') })).toThrow(/unknown section/);
	});

	it('gives each directory of pages an index, so it is not a 403', () => {
		const root = fixture();
		const out = path.join(root, 'build');
		buildDocs({ repoRoot: root, outDir: out });
		expect(readFileSync(path.join(out, 'docs/client/index.html'), 'utf8')).toContain('href="/docs/client/errors.html"');
	});

	it('fails the build when a published file holds something the audit forbids', () => {
		const root = fixture();
		writeFileSync(path.join(root, 'docs/public/overview.md'), '# Overview\n\nit runs in kube-system at 192.168.77.10\n');
		expect(() => buildDocs({ repoRoot: root, outDir: path.join(root, 'b') })).toThrow(/audit failed[\s\S]*kube-system/);
	});

	it('strips issue ids from the published copies but not the source', () => {
		const root = fixture();
		writeFileSync(path.join(root, 'docs/public/overview.md'), '# Overview\n\nAdded later (IMM-2218).\n');
		buildDocs({ repoRoot: root, outDir: path.join(root, 'b') });
		expect(readFileSync(path.join(root, 'b/docs/overview.md'), 'utf8')).toContain('Added later.');
		expect(readFileSync(path.join(root, 'docs/public/overview.md'), 'utf8')).toContain('IMM-2218');
	});

	it('fails when a listed source is missing', () => {
		const root = fixture();
		const m = { ...manifest, pages: [{ ...manifest.pages[0], source: 'docs/public/missing.md' }] };
		writeFileSync(path.join(root, 'docs/public/manifest.json'), JSON.stringify(m));
		expect(() => buildDocs({ repoRoot: root, outDir: path.join(root, 'b') })).toThrow(/ENOENT/);
	});
});

describe('stripInternal', () => {
	// One case per shape an id takes; each result must read cleanly and pass the audit.
	it.each([
		['a trailing parenthetical', 'by URL (IMM-2220). The server', 'by URL. The server'],
		['a parenthetical before a colon', 'a second turn (IMM-2218):', 'a second turn:'],
		['a parenthetical of several ids', 'pass it (IMM-2197, IMM-2198): yes', 'pass it: yes'],
		['an id at the end of a parenthetical', '(cancel turn, IMM-2452) while', '(cancel turn) while'],
		['an id at the start of a parenthetical', '(IMM-2201; the old cap is gone)', '(the old cap is gone)'],
		['an id as a parenthetical subject', '(IMM-2638 removed the idle timeout)', '(removed the idle timeout)'],
		['a "Changed in" prefix', '**Changed in IMM-2197:** a plain string is no longer text.', 'a plain string is no longer text.'],
		['a heading', '## Breaking change in IMM-2662 (client v0.4.0)', '## Breaking change (client v0.4.0)'],
		['a server older than an id', '(a server older than IMM-2198) is an error', '(an older server) is an error'],
		['a server before an id, with more', '(a server before IMM-2198, or hand-built)', '(an older server, or hand-built)'],
		['a server with an id', 'needs a server with IMM-2198; an older one', 'needs a current server; an older one'],
		['stored before an id', 'a message a server stored before IMM-2212.', 'a message a server stored by an older server.'],
		['a leading Since', 'Since IMM-2467 `WaitForReply` follows events.', '`WaitForReply` follows events.'],
		['a mid-sentence since', 'unique within a session since IMM-2209; a log', 'unique within a session; a log'],
		['an inline since', '(`Provider` since IMM-2204): `resp`', '(`Provider`): `resp`'],
		['a migration number', 'since migration 000030 it reads', 'since a migration it reads'],
		['the breaking-changes list line', 'a\n- [Breaking changes](docs/breaking-changes.md): the IMM-1, IMM-2 and IMM-3 migrations.\nb', 'a\nb']
	])('%s', (_shape, input, want) => {
		const got = stripInternal(input);
		expect(got).toBe(want);
		expect(auditText('x', got)).toEqual([]);
		expect(got).not.toMatch(/earlier change/);
	});

	it('cleans the ids a spec description holds', () => {
		const out = filterSpec({
			paths: { '/a': { get: { summary: 's', description: 'IMM-2652. Absent when 0 (IMM-1), as IMM-2 records rollout' } } }
		});
		expect(out.paths['/a'].get.description).toBe('Absent when 0');
	});
});

describe('the docs audit', () => {
	// Positive controls: each rule must fire on its own kind of text.
	it.each([
		['a private IPv4 address', 'at 192.168.77.10:30080'],
		['a private IPv4 address', 'range 10.96.0.0/12'],
		['a cluster-internal DNS name', 'api.ns.svc.cluster.local'],
		['an internal issue id', 'see IMM-2806'],
		['the operator domain', 'huddle.immutablesoftware.dev'],
		['a floor namespace', 'the kube-system namespace'],
		['a floor namespace', 'the cilium-secrets namespace'],
		['a floor namespace', 'argocd'],
		['a floor namespace prefix', 'ServiceAccount proj-<id>'],
		['a floor namespace prefix', 'runs in huddle-go-dev'],
		['the hidden label', 'labelled huddle-go/hidden=true'],
		['an operator setting', 'set HUDDLE_RUNTIME_KUBERNETES_X'],
		['a secrets namespace or proxy', 'through sealed-secrets'],
		['the namespace floor list', 'the floor: ingress-nginx, registry, woodpecker']
	])('catches %s in %j', (what, text) => {
		expect(auditText('t', text).join('\n')).toContain(what);
	});

	it('lets the product name, ordinary words and example hosts through', () => {
		for (const ok of ['github.com/andrewmyhre/huddle/client', 'an image registry', 'huddle.example.com', 'a pai-less sentence', '203.0.113.10']) {
			expect(auditText('t', ok), ok).toEqual([]);
		}
	});
});

describe('filterSpec on the real spec', () => {
	const out = filterSpec(spec);
	const paths = Object.keys(out.paths);

	it('drops admin, kube-access, kubernetes and egress discovery, and keeps the session API', () => {
		expect(Object.keys(spec.paths).some((p) => p.startsWith('/api/v1/admin/'))).toBe(true); // the control: the source has them
		expect(paths.filter((p) => p.startsWith('/api/v1/admin/') || p.endsWith('/kube-access') || p.endsWith('/kubernetes') || p.includes('/egress/discovered'))).toEqual([]);
		expect(paths.some((p) => p.includes('/sessions'))).toBe(true);
		expect(paths.length).toBeLessThan(Object.keys(spec.paths).length);
	});

	it('leaves egress operations with their summary only', () => {
		const egress = paths.filter((p) => p.includes('/egress'));
		expect(egress.length).toBeGreaterThan(0);
		for (const p of egress) {
			for (const op of Object.values(out.paths[p]) as { summary?: string; description?: string }[]) {
				if (op.description) expect(op.description).toBe(op.summary);
			}
		}
	});

	it('prunes the schemas only the dropped paths used', () => {
		expect(Object.keys(out.components.schemas).length).toBeLessThan(Object.keys(spec.components.schemas).length);
		const text = JSON.stringify(out);
		for (const ref of text.match(/#\/components\/schemas\/[A-Za-z0-9_.-]+/g) ?? []) {
			expect(out.components.schemas[ref.split('/').pop()!], ref).toBeDefined();
		}
	});

	it('passes the audit, which fails on the unfiltered spec', () => {
		expect(auditText('openapi.json', JSON.stringify(out))).toEqual([]);
		expect(auditText('openapi.json', JSON.stringify(spec)).length).toBeGreaterThan(0);
	});
});
