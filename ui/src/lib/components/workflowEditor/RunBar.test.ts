import { describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import type { WorkflowRunDetail } from '$lib/api/workflowRuns';
import RunBar from './RunBar.svelte';
import type { EditorRun } from './run.svelte';

// IMM-3236: the run bar names a run's permission mode when it is more than Ask.
const project = { id: 'p-1', name: 'Research', slug: 'research', organization_slug: 'acme' };
const run = (permission_mode: WorkflowRunDetail['permission_mode']): EditorRun => ({
	id: 'r-1',
	project,
	status: 'running',
	detail: { id: 'r-1', status: 'running', created_at: '2026-12-12T10:00:00Z', permission_mode } as unknown as WorkflowRunDetail
});
const show = (r: EditorRun) => render(RunBar, { props: { run: r, live: true, now: Date.parse('2026-12-12T10:01:00Z'), onback: vi.fn() } });

describe('the run bar’s permission mode chip (IMM-3236)', () => {
	it.each([
		['auto', 'Auto'],
		['accept_edits', 'Auto-accept edits']
	] as const)('shows %s as "%s"', (mode, name) => {
		show(run(mode));
		const chip = screen.getByTestId('run-mode-chip');
		expect(chip.textContent).toBe(`Permission mode: ${name}`);
		expect(chip.dataset.mode).toBe(mode);
	});

	it.each([['ask'], [null]] as const)('shows nothing for %s (Ask, or inherited with no effective mode in the read)', (mode) => {
		show(run(mode));
		expect(screen.queryByTestId('run-mode-chip')).toBeNull();
	});
});
