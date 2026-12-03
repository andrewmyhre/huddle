import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import type { Session } from '$lib/api';
import { newConv } from '$lib/components/sessions/sessionState';
import { SessionController } from '$lib/components/sessions/sessionController.svelte';
import SessionThread from '$lib/components/sessions/SessionThread.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn().mockResolvedValue({ default: null, providers: [] }), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn(), processNextRequest: vi.fn() };
});

// IMM-2550: the session stream's header on the Sessions dashboard. The Project page's Chat and Files tabs take the
// place of the status pip, and sit outside the stream so they stay while it scrolls. happy-dom does no layout, so
// "stays visible" is pinned as the structure (tabs not inside the stream) and the sticky rule.

const conv = { id: 'c-1', title: 'My session', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

function open() {
	const ctrl = new SessionController('p');
	ctrl.session = newConv(conv) as never;
	render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
	return ctrl;
}

afterEach(cleanup);

describe('the session thread draws no header of its own (IMM-2550, IMM-2668)', () => {
	it('has no status pip, tab bar or title row: the page bar carries the title and the tabs', () => {
		const ctrl = open();
		expect(document.querySelector('.status')).toBeNull();
		expect(screen.queryByText('Running')).toBeNull();
		expect(screen.queryByRole('navigation', { name: 'Project' })).toBeNull();
		expect(screen.queryByTestId('session-tabs')).toBeNull();
		expect(screen.queryByTestId('session-head')).toBeNull();
		ctrl.destroy();
	});

	it('keeps the harness-stalled alert, in a row of its own', () => {
		const ctrl = new SessionController('p');
		const c = newConv(conv) as never as { view: unknown };
		c.view = { roots: [], lost: true };
		ctrl.session = c as never;
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
		expect(within(screen.getByTestId('session-head')).getByRole('alert').textContent).toContain('No heartbeat');
		ctrl.destroy();
	});

	it('has none of the in-thread header code left: no pinned tabs, no title or lede styles', () => {
		const src = readFileSync('src/lib/components/sessions/SessionThread.svelte', 'utf8');
		expect(src).not.toMatch(/tabsInBar|\n\t\.pinned \{|\.lede|SessionTitle|ProjectTabs|--sticky-top/);
	});
});

describe('the thread keeps a heading for focus on a phone (IMM-2667)', () => {
	const phoneThread = () => {
		const ctrl = new SessionController('p');
		ctrl.session = newConv(conv) as never;
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
		return ctrl;
	};

	it('has a hidden, focusable heading that the thread can land focus on, named apart from the title in the bar', () => {
		const ctrl = phoneThread();
		const h = screen.getByTestId('thread-heading');
		expect(h.tagName).toBe('H2');
		expect(h.getAttribute('tabindex')).toBe('-1');
		expect(h.classList.contains('visually-hidden')).toBe(true);
		// The bar's heading owns the bare title; this one reads "Thread: ...", so a heading list has no duplicate.
		expect(h.textContent).toBe('Thread: My session');
		expect(screen.queryByRole('heading', { name: 'My session' })).toBeNull();
		h.focus();
		expect(document.activeElement).toBe(h);
		// No title row and no second visible title in the thread.
		expect(screen.queryByTestId('session-head')).toBeNull();
		ctrl.destroy();
	});
});

describe('the glyph tabs (IMM-2667)', () => {
	const css = readFileSync('src/lib/components/ProjectTabs.svelte', 'utf8');

	it('marks only the current tab in forced colors, at every width (IMM-2668)', () => {
		const forced = css.slice(css.indexOf('@media (forced-colors: active)'));
		// Not scoped to .glyphs: a labelled desktop tab has the same transparent border that forced colors paints.
		expect(forced).toMatch(/^@media \(forced-colors: active\) \{\s*a \{[^}]*border-bottom-style: none;/);
		expect(forced).toMatch(/a\.current \{[^}]*border-bottom-style: solid;[^}]*border-bottom-color: Highlight;/);
		expect(forced).not.toContain('.glyphs');
	});

	it('shows the glyph after the rules that hide it, so a phone does not draw empty tabs', () => {
		const show = css.indexOf('.glyphs a svg {');
		expect(show).toBeGreaterThan(css.lastIndexOf('.many a svg {'));
		expect(show).toBeGreaterThan(css.lastIndexOf('a svg {\n\t\t\tdisplay: none;'));
	});
});

describe('the left pane is pinned beside the scrolling page (IMM-2550, IMM-2938)', () => {
	const shellSrc = readFileSync('src/lib/components/AppShell.svelte', 'utf8');
	const style = shellSrc.slice(shellSrc.indexOf('<style>'));
	const rule = (sel: string, from = style) => new RegExp(`(?:^|\\n)\\s*${sel.replace(/[.]/g, '\\.')}\\s*{([^}]*)}`).exec(from)?.[1] ?? '';

	it('sticks the left pane to the viewport, as tall as it, its content scrolling inside it', () => {
		const m = rule('.left');
		expect(m).toMatch(/position:\s*sticky/);
		expect(m).toMatch(/top:\s*0/);
		expect(m).toMatch(/height:\s*100dvh/);
		expect(m).toMatch(/align-self:\s*start/);
		expect(rule('.left-body')).toMatch(/overflow-y:\s*auto/);
	});

	it('keeps the left pane out of the scrolling content: the shell holds the two panes as siblings', () => {
		expect(shellSrc).toMatch(/<\/aside>\s*<div class="main"/);
		expect(shellSrc).toMatch(/<div class="content">\s*{@render children\(\)}/);
	});

	it('is one pane at a time on a phone, not a viewport-tall column', () => {
		const phone = rule('.shell.phone .left');
		expect(phone).toMatch(/position:\s*static/);
		expect(rule('.shell.phone')).toMatch(/display:\s*block/);
	});

	// IMM-2589: on a phone the bar was position: relative, so it scrolled away with the session and the menu was
	// out of reach past the top. The bar is pinned, and the session's sticky rows sit below it.
	it('pins the bar at the top of a phone, with the main pane as its containing block (IMM-2589)', () => {
		const shell = rule('.shell.phone');
		expect(shell).not.toMatch(/grid-template/);
		const bar = rule('.shell.phone .phone-bar');
		expect(bar).toMatch(/position:\s*sticky;/);
		expect(bar).not.toMatch(/position:\s*relative/);
		expect(bar).toMatch(/top:\s*0;/);
		expect(bar).toMatch(/z-index:\s*9;/);
		expect(bar).toMatch(/background:\s*var\(--page\)/);
		expect(shell).toMatch(/--menu-bar:\s*calc\(var\(--touch\)\s*\+\s*0\.5rem\s*\+\s*1px\)/);
	});

	it('stacks the phone session header and tabs below the menu bar, not under it (IMM-2589)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(page).toMatch(/\.topbar \{[^}]*position: sticky;[^}]*top: var\(--menu-bar, 0px\)[^}]*z-index: 8/);
	});
});

describe('the permission mode is not in the session header any more (IMM-2586)', () => {
	function openWith(mode: 'ask' | 'auto' | undefined, status = 'running') {
		const ctrl = new SessionController('p');
		const c = { ...conv, status, permission_mode: mode } as unknown as Session;
		ctrl.session = newConv(c) as never;
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
		return ctrl;
	}

	it('keeps Auto out of the header and puts the chip and the button in the status row', () => {
		const ctrl = openWith('auto');
		expect(screen.queryByTestId('session-head')).toBeNull();
		expect(within(screen.getByTestId('status-row')).getByTestId('auto-badge')).toBeTruthy();
		expect(within(screen.getByTestId('status-row')).getByRole('button', { name: 'Permission mode: Auto' })).toBeTruthy();
		ctrl.destroy();
	});

	it('shows no chip in Ask, and still offers the button on an open session', () => {
		const ctrl = openWith('ask');
		expect(screen.queryByTestId('auto-badge')).toBeNull();
		expect(screen.getByRole('button', { name: 'Permission mode: Manual' })).toBeTruthy();
		ctrl.destroy();
	});

	it('keeps the chip but offers no button on a closed session', () => {
		const ctrl = openWith('auto', 'stopped');
		expect(screen.getByTestId('auto-badge')).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Permission mode/ })).toBeNull();
		ctrl.destroy();
	});
});

describe('Allow all in the comms area (IMM-2582)', () => {
	const held = (id: string) => ({ request_id: id, tool_call_id: id, tool_name: 'Bash', input_json: '{"command":"ls"}', input_truncated: false, answered: false, suggestions: [], always_allow: [] });
	function openWithPrompts(n: number) {
		const ctrl = new SessionController('p');
		const s = newConv(conv) as never as { view: unknown };
		s.view = { roots: [{ name: 'a', state: 'WORKING', permission_requests: Array.from({ length: n }, (_, i) => held(`r${i}`)), children: [] }] };
		ctrl.session = s as never;
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
		return ctrl;
	}

	it('is under the waiting bar, not in the header, when more than one prompt waits', () => {
		const ctrl = openWithPrompts(2);
		expect(screen.queryByTestId('session-head')).toBeNull();
		const btn = screen.getByRole('button', { name: /Allow all 2 pending prompts/ });
		expect(btn.closest('.follow')).toBeTruthy();
		expect(screen.getByTestId('allow-all').previousElementSibling).toBe(screen.getByTestId('waiting-bar'));
		ctrl.destroy();
	});

	it('sends each prompt through the controller\'s answer', async () => {
		const ctrl = new SessionController('p');
		const answer = vi.fn().mockResolvedValue(true);
		ctrl.answerPrompt = answer;
		const s = newConv(conv) as never as { view: unknown };
		s.view = { roots: [{ name: 'a', state: 'WORKING', permission_requests: [held('r0'), held('r1')], children: [] }] };
		ctrl.session = s as never;
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research' }, tab: 'chat' });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 2 pending prompts/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 2' }));
		await waitFor(() => expect(answer.mock.calls).toEqual([['r0', { allow: true }], ['r1', { allow: true }]]));
		ctrl.destroy();
	});

	it('is not there for a single prompt', () => {
		const ctrl = openWithPrompts(1);
		expect(screen.queryByRole('button', { name: /Allow all/ })).toBeNull();
		ctrl.destroy();
	});
});

// IMM-2866: the page's top menu (the sticky bar with the title, edit, tabs and New session) covered the sub-agent tabs
// and the first rows of the stream. happy-dom does no layout, so the guard pins the structure: the page measures the
// stack of sticky bars above the stream, and the stream and its tabs stop below that stack.
describe('the stream stops below the sticky top menu (IMM-2866)', () => {
	it('measures the page bar and the menu bar into one stack height, kept current by a ResizeObserver', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(page).toMatch(/shell\.style\.setProperty\('--page-bar', `\$\{barH\}px`\)/);
		expect(page).toMatch(/shell\.style\.setProperty\('--stuck-h', `\$\{menuH \+ barH\}px`\)/);
		expect(page).toMatch(/shell\.style\.setProperty\('--stuck-h', `\$\{barH\}px`\)/);
		expect(page).toMatch(/ro\.observe\(bar\)/);
		expect(page).toMatch(/shell\.style\.removeProperty\('--stuck-h'\)/);
	});

	it('scrolls the stream and its focus targets to a point below the stack', () => {
		const thread = readFileSync('src/lib/components/sessions/SessionThread.svelte', 'utf8');
		expect(thread).toMatch(/\n\th2,\n\th3,\n\t\.streambox,\n\t\.agentbox \{\n\t\tscroll-margin-top: calc\(var\(--stuck-h, 0px\) \+ var\(--tabs-h, 0px\) \+ 0\.5rem\);\n\t\}/);
	});

	it('keeps the sub-agent tabs under the stack as the stream scrolls beneath them', () => {
		const bar = readFileSync('src/lib/components/sessions/AgentTabBar.svelte', 'utf8');
		const rule = /\.bar \{([^}]*)\}/.exec(bar)?.[1] ?? '';
		expect(rule).toMatch(/position: sticky;/);
		expect(rule).toMatch(/top: var\(--stuck-h, 0px\);/);
		expect(rule).toMatch(/z-index: 7;/);
	});

	it('measures the tab bar into --tabs-h on its host, kept current by a ResizeObserver, and removes it on teardown', () => {
		const bar = readFileSync('src/lib/components/sessions/AgentTabBar.svelte', 'utf8');
		expect(bar).toMatch(/bind:this=\{bar\}/);
		expect(bar).toMatch(/host\.style\.setProperty\('--tabs-h', `\$\{el\.getBoundingClientRect\(\)\.height\}px`\)/);
		expect(bar).toMatch(/ro\.observe\(el\)/);
		expect(bar).toMatch(/host\.style\.removeProperty\('--tabs-h'\)/);
	});

	it('unsticks the tab bar on a short viewport, so the stream keeps its room (phone with keyboard, landscape)', () => {
		const bar = readFileSync('src/lib/components/sessions/AgentTabBar.svelte', 'utf8');
		const media = /@media \(max-height: 500px\) \{\s*\.bar \{([^}]*)\}/.exec(bar)?.[1] ?? '';
		expect(media).toMatch(/position: static;/);
		expect(media).not.toMatch(/sticky/);
	});
});
