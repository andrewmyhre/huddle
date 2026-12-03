import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import SessionStream from '../SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { DisplaySettings, LabEvent } from '$lib/api';
import { visibleEntries } from '$lib/displayFilter';
import { foldToolCalls } from '$lib/foldToolCalls';

// IMM-2681: a tool call is one collapsed row.
afterEach(cleanup);

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;

const CMD = "cd /tmp && node -e 'fetch(\"http://example.test\").then(r => r.text()).then(console.log)'";
const INPUT = JSON.stringify({ command: CMD });
const requested = (seq = 1) => ev(seq, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: INPUT });
const started = (seq = 2, name = 'Bash', input = INPUT) => ev(seq, 'tool_started', { tool_call_id: 'c1', name, input_summary: input, input_json: input });
const resolved = (seq = 3, by = 'PERMISSION_ANSWERER_AUTO', outcome = 'PERMISSION_OUTCOME_ALLOWED', answerer = '') =>
	ev(seq, 'permission_resolved', { request_id: 'r1', outcome, answered_by: by, answerer });
const finished = (seq = 4, status = 'TOOL_STATUS_SUCCEEDED', output = 'hello', error = '') => ev(seq, 'tool_finished', { tool_call_id: 'c1', status, output, error });

const on: DisplaySettings = { messages: true, thoughts: true, tool_uses: true, hooks: true, timestamps: true };
const off: DisplaySettings = { ...on, tool_uses: false };

function mount(events: LabEvent[], display: DisplaySettings = on, extra: Record<string, unknown> = {}) {
	const all = sessionStream([], events, false);
	const entries = foldToolCalls(visibleEntries(all, display));
	return render(SessionStream, { entries, ...extra });
}

const live = { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: INPUT, input_truncated: false, answered: false, suggestions: [], always_allow: [] };

describe('one row per tool call (IMM-2681)', () => {
	it('five events of an auto-allowed Bash call render exactly one row with no card', () => {
		const { container } = mount([started(1), requested(2), resolved(3), finished(4)]);
		expect(container.querySelectorAll('li.entry')).toHaveLength(1);
		expect(container.querySelector('[aria-label="Permission prompt"]')).toBeNull();
		expect(container.textContent).not.toContain('Allowed by Auto mode');
		expect(container.querySelector('li')!.getAttribute('data-state')).toBe('done');
	});

	it('reads a Bash call as Ran and the command, one line, monospace', () => {
		const { container } = mount([started(1), finished(2)]);
		const row = container.querySelector('li.folded')!;
		expect(row.querySelector('.verb')!.textContent).toBe('Ran');
		expect(row.querySelector('code.target')!.textContent).toBe(CMD);
		expect(row.querySelector('.toolsummary')!.textContent).toBe(`Ran ${CMD}`);
	});

	it('summarises other tools', () => {
		const text = (name: string, input: Record<string, unknown>) => {
			const { container, unmount } = mount([started(1, name, JSON.stringify(input)), finished(2)]);
			const t = container.querySelector('.toolsummary')!.textContent;
			unmount();
			return t;
		};
		expect(text('Read', { file_path: '/a/b.ts' })).toBe('Read /a/b.ts');
		expect(text('Edit', { file_path: '/a/b.ts' })).toBe('Edited /a/b.ts');
		expect(text('Write', { file_path: '/a/b.ts' })).toBe('Wrote /a/b.ts');
		expect(text('Grep', { pattern: 'foo' })).toBe('Grep foo');
		expect(text('WebFetch', { url: 'https://x.dev' })).toBe('WebFetch https://x.dev');
		expect(text('mcp__linear__get_issue', { id: 'IMM-1' })).toBe('linear: get_issue IMM-1');
		expect(text('Mystery', { a: 1, b: 'two' })).toBe('Mystery two');
	});

	it('expanding shows the output, and the full input only on its own toggle', async () => {
		const { container } = mount([started(1), finished(2, 'TOOL_STATUS_SUCCEEDED', 'hello world')]);
		const btn = container.querySelector('button.fold')!;
		expect(container.textContent).not.toContain('hello world');
		await fireEvent.click(btn);
		expect(container.querySelector('pre.output')!.textContent).toBe('hello world');
		expect(container.querySelector('pre.input')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Show input' }));
		expect(container.querySelector('pre.input')!.textContent).toContain('"command"');
	});

	it('caps the output at 20 lines with Show more', async () => {
		const out = Array.from({ length: 45 }, (_, i) => `line ${i + 1}`).join('\n');
		const { container } = mount([started(1), finished(2, 'TOOL_STATUS_SUCCEEDED', out)]);
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.querySelector('pre.output')!.textContent!.split('\n')).toHaveLength(20);
		await fireEvent.click(screen.getByRole('button', { name: /Show more \(25 more lines\)/ }));
		expect(container.querySelector('pre.output')!.textContent!.split('\n')).toHaveLength(45);
		expect(screen.queryByRole('button', { name: /Show more/ })).toBeNull();
	});

	it('caps 21 lines at 20 and offers the one more', async () => {
		const out = Array.from({ length: 21 }, (_, i) => `l${i}`).join('\n');
		const { container } = mount([started(1), finished(2, 'TOOL_STATUS_SUCCEEDED', out)]);
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.querySelector('pre.output')!.textContent!.split('\n')).toHaveLength(20);
		expect(screen.getByRole('button', { name: /Show more \(1 more line\)/ })).toBeTruthy();
	});

	it('shows exactly 20 lines with no Show more', async () => {
		const out = Array.from({ length: 20 }, (_, i) => `l${i}`).join('\n');
		const { container } = mount([started(1), finished(2, 'TOOL_STATUS_SUCCEEDED', out)]);
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(screen.queryByRole('button', { name: /Show more/ })).toBeNull();
	});
});

describe('state on the collapsed row (IMM-2681)', () => {
	it('a running call says running', () => {
		const { container } = mount([started(1)]);
		expect(container.querySelector('li')!.getAttribute('data-state')).toBe('running');
		expect(screen.getByTestId('call-running').textContent).toContain('running');
	});

	it('a failed call shows an error marker and the error when expanded', async () => {
		const { container } = mount([started(1), finished(2, 'TOOL_STATUS_ERRORED', '', 'exit 2')]);
		expect(screen.getByTestId('call-failed').textContent).toContain('error');
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.querySelector('pre.output')!.textContent).toBe('exit 2');
		expect(container.querySelector('pre.output')!.classList.contains('failed')).toBe(true);
	});

	it('a denied call shows denied', () => {
		mount([requested(1), started(2), resolved(3, 'PERMISSION_ANSWERER_PERSON', 'PERMISSION_OUTCOME_DENIED', 'u')]);
		expect(screen.getByTestId('call-denied').textContent).toContain('denied');
	});
});

describe('permissions on the row (IMM-2681)', () => {
	it('a prompt waiting on a person keeps its full prompt and buttons', () => {
		const { container } = mount([started(1), requested(2)], on, { pending: new Map([['r1', live]]), answer: async () => {} });
		expect(container.querySelectorAll('li.folded')).toHaveLength(1);
		expect(container.querySelector('li')!.getAttribute('data-state')).toBe('pending');
		expect(screen.getByText(/The agent wants to run/)).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Allow' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Deny' })).toBeTruthy();
	});

	it('once answered by a person the card collapses into the row with an allowed-by note', () => {
		const { container } = mount([started(1), requested(2), resolved(3, 'PERMISSION_ANSWERER_PERSON', 'PERMISSION_OUTCOME_ALLOWED', 'u')], on, { meID: 'u' });
		expect(container.querySelector('[aria-label="Permission prompt"]')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		expect(container.querySelector('button.fold')!.textContent).toContain('allowed by you');
	});

	it('an auto-allowed call has no note on the row and an auto tag only when expanded', async () => {
		const { container } = mount([started(1), requested(2), resolved(3), finished(4)]);
		const btn = container.querySelector('button.fold')!;
		expect(btn.textContent).not.toContain('allowed');
		expect(container.querySelector('.autotag')).toBeNull();
		await fireEvent.click(btn);
		expect(container.querySelector('.autotag')!.textContent).toBe('auto');
	});
});

describe('a call a person allowed (IMM-2681)', () => {
	it('has no auto tag when expanded', async () => {
		const { container } = mount([started(1), requested(2), resolved(3, 'PERMISSION_ANSWERER_PERSON', 'PERMISSION_OUTCOME_ALLOWED', 'u'), finished(4)]);
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.querySelector('.autotag')).toBeNull();
	});
});

describe('odd streams (IMM-2681)', () => {
	it('a tool named constructor or __proto__ still renders one row', () => {
		for (const name of ['constructor', '__proto__', 'toString']) {
			const { container, unmount } = mount([started(1, name, '{"a":"x"}'), finished(2)]);
			expect(container.querySelectorAll('li.folded')).toHaveLength(1);
			unmount();
		}
	});

	it('two prompts pending on one call show both Allow and Deny', () => {
		const second = ev(3, 'permission_requested', { request_id: 'r2', tool_call_id: 'c1', tool_name: 'Bash', input_json: INPUT });
		const live2 = { ...live, request_id: 'r2' };
		const { container } = mount([started(1), requested(2), second], on, { pending: new Map([['r1', live], ['r2', live2]]), answer: async () => {} });
		expect(container.querySelectorAll('li.folded')).toHaveLength(1);
		expect(screen.getAllByRole('button', { name: 'Allow' })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: 'Deny' })).toHaveLength(2);
	});

	it('a duplicate tool_started stays one row', () => {
		const { container } = mount([started(1), started(2), finished(3)]);
		expect(container.querySelectorAll('li.folded')).toHaveLength(1);
	});

	it('a tool_finished before its start still folds into one row', () => {
		const { container } = mount([finished(1), started(2)]);
		expect(container.querySelectorAll('li.entry')).toHaveLength(1);
		expect(container.querySelector('li')!.getAttribute('data-state')).toBe('done');
	});

	it('a tool_finished with no start stays a raw row and does not throw', () => {
		const { container } = mount([finished(1)]);
		expect(container.querySelectorAll('li.entry')).toHaveLength(1);
		expect(container.querySelector('li.folded')).toBeNull();
	});
});

describe('filter and accessibility (IMM-2681)', () => {
	it('with Tool uses off the row is hidden', () => {
		const { container } = mount([started(1), requested(2), resolved(3), finished(4)], off);
		expect(container.querySelector('li')).toBeNull();
	});

	it('with Tool uses off a held prompt still shows as a card', () => {
		const all = sessionStream([], [started(1), requested(2)], false);
		const entries = foldToolCalls(visibleEntries(all, off, new Set(['r1'])));
		render(SessionStream, { entries, pending: new Map([['r1', live]]), answer: async () => {} });
		expect(screen.getByRole('button', { name: 'Allow' })).toBeTruthy();
	});

	it('the toggle is a button with aria-expanded that controls the body', async () => {
		const { container } = mount([started(1), finished(2)]);
		const btn = container.querySelector('button.fold')!;
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		expect(document.getElementById(btn.getAttribute('aria-controls')!)).toBeTruthy();
	});
});
