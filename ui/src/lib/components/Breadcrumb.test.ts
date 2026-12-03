import { readFileSync } from 'node:fs';
import { readdirSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/svelte';
import Breadcrumb from './Breadcrumb.svelte';

// IMM-2797 (nav-review R7): the one breadcrumb, and the phone collapse to a back arrow and the parent's name.
afterEach(cleanup);

const trail = [{ label: 'Acme', href: '/orgs/acme' }, { label: 'Web', href: '/projects/web' }, { label: 'My session' }];
const css = readFileSync('src/lib/components/Breadcrumb.svelte', 'utf8');

describe('Breadcrumb', () => {
	it('is a navigation landmark named Breadcrumb, an ordered list of the trail', () => {
		render(Breadcrumb, { items: trail });
		const nav = screen.getByRole('navigation', { name: 'Breadcrumb' });
		expect([...nav.querySelectorAll('li')].map((li) => li.textContent?.trim())).toEqual(['Acme', 'Web', 'My session']);
		expect(nav.querySelector('ol')).not.toBeNull();
	});

	it('links every item but the last, which is the current page and no link', () => {
		render(Breadcrumb, { items: trail });
		const nav = screen.getByRole('navigation', { name: 'Breadcrumb' });
		expect(within(nav).getAllByRole('link').map((a) => a.getAttribute('href'))).toEqual(['/orgs/acme', '/projects/web']);
		const current = nav.querySelectorAll('[aria-current="page"]');
		expect(current).toHaveLength(1);
		expect(current[0].textContent).toBe('My session');
		expect(current[0].closest('a')).toBeNull();
	});

	it('does not link the last item even when it carries an href', () => {
		render(Breadcrumb, { items: [{ label: 'A', href: '/a' }, { label: 'B', href: '/b' }] });
		expect(screen.getAllByRole('link').map((a) => a.textContent?.trim())).toEqual(['A']);
	});

	it('marks the parent (the item before the page) as the one a phone keeps, with a decorative arrow', () => {
		render(Breadcrumb, { items: trail });
		const nav = screen.getByRole('navigation', { name: 'Breadcrumb' });
		const kept = nav.querySelectorAll('li.parent');
		expect(kept).toHaveLength(1);
		expect(kept[0].textContent?.trim()).toBe('Web');
		const arrow = kept[0].querySelector('svg.arrow');
		expect(arrow?.getAttribute('aria-hidden')).toBe('true');
		expect(nav.querySelectorAll('svg')).toHaveLength(1);
	});

	it('takes the nearest linked ancestor as the parent when an item between has no link', () => {
		render(Breadcrumb, { items: [{ label: 'A', href: '/a' }, { label: 'B' }, { label: 'C' }] });
		expect(screen.getByRole('navigation').querySelector('li.parent')?.textContent?.trim()).toBe('A');
	});

	it('has no parent for a trail of one', () => {
		render(Breadcrumb, { items: [{ label: 'Only' }] });
		expect(screen.getByRole('navigation').querySelector('li.parent')).toBeNull();
	});

	it('collapses up to 760px to the parent alone, in a 44px target', () => {
		const phone = css.slice(css.indexOf('@media (max-width: 760px)'));
		expect(phone).toMatch(/li:not\(\.parent\) \{\s*display: none;/);
		expect(phone).toMatch(/li\.parent a \{\s*min-width: var\(--touch, 44px\);/);
		expect(phone).toMatch(/\.arrow \{\s*display: block;/);
		expect(css).toMatch(/\.arrow \{\s*display: none;/);
		expect(css).toMatch(/\ta \{[^}]*min-height: var\(--touch, 44px\);/);
	});
});

describe('the ad hoc backs are gone (IMM-2797)', () => {
	// A walk over src/ (no git, no child process, so it cannot pass because a tool is missing); tests are skipped, as they name the old text.
	const sources = (dir = 'src'): string[] =>
		readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
			const p = join(dir, e.name);
			if (e.isDirectory()) return sources(p);
			return /\.(svelte|ts)$/.test(e.name) && !e.name.endsWith('.test.ts') ? [p] : [];
		});
	const hits = (literal: string) => sources().filter((f) => readFileSync(f, 'utf8').includes(literal));

	it('finds a literal that is there (the control: an empty walk would pass every check below)', () => {
		expect(hits('Breadcrumb')).toContain('src/lib/components/Breadcrumb.svelte');
	});

	it('has no "Back to projects" link, ProjectTabs back arrow, or hand-made org crumb left in a route or component', () => {
		expect(hits('>Back to projects</a>')).toEqual([]);
		expect(hits('aria-label="Back to projects"')).toEqual([]);
		expect(hits('class="crumb"><a href="/orgs">')).toEqual([]);
		expect(hits('SessionCrumb')).toEqual([]);
		expect(readFileSync('src/lib/components/ProjectTabs.svelte', 'utf8')).not.toMatch(/\bback\b/);
	});
});
