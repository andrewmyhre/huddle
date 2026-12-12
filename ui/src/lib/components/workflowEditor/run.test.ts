import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, type Project } from '$lib/api';
import type { WorkflowRunDetail, WorkflowRunsRegistry } from '$lib/api/workflowRuns';
import { research } from '$lib/testing/orgFixtures';
import { EditorRunState, isLive, runnableProjects } from './run.svelte';

const detail = (status: WorkflowRunDetail['status'], id = 'r-1') => ({ id, status, workflow_id: 'w-1', steps: [] }) as unknown as WorkflowRunDetail;
const project = { id: research.id, name: 'Research', slug: 'research', organization_slug: 'acme' };

function fakeRuns() {
	const api = { get: vi.fn(), cancel: vi.fn(), answerGate: vi.fn() };
	return { api, registry: vi.fn(() => api as unknown as WorkflowRunsRegistry) };
}

describe('runnableProjects (IMM-3212)', () => {
	const p = (id: string, org = research.organization_id): Project => ({ ...research, id, name: id, slug: id, organization_id: org });
	it('keeps the organization’s projects where the person may both run workflows and read runs', () => {
		const access = {
			canRunWorkflows: (id: string) => id !== 'no-run',
			canReadWorkflowRuns: (id: string) => id !== 'no-read'
		};
		const got = runnableProjects([p('both'), p('no-run'), p('no-read'), p('elsewhere', 'other-org')], research.organization_id, access);
		expect(got).toEqual([{ id: 'both', name: 'both', slug: 'both', organization_slug: 'acme' }]);
	});
});

describe('EditorRunState (IMM-3212)', () => {
	beforeEach(() => vi.useFakeTimers());
	afterEach(() => vi.useRealTimers());

	it('is live while pending, running or waiting', () => {
		expect(['pending', 'running', 'waiting'].map((s) => isLive(s as WorkflowRunDetail['status']))).toEqual([true, true, true]);
		expect(['finished', 'failed', 'cancelled'].map((s) => isLive(s as WorkflowRunDetail['status']))).toEqual([false, false, false]);
		expect(isLive(undefined)).toBe(false);
	});

	it('stores a started run, reads it at once and every 3s while live, then stops reading', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValueOnce(detail('running')).mockResolvedValueOnce(detail('running')).mockResolvedValueOnce(detail('finished'));
		const run = new EditorRunState({ registry });
		run.started(project, detail('pending'));
		expect(run.current).toMatchObject({ id: 'r-1', project, status: 'pending' });
		expect(run.live).toBe(true);
		await vi.advanceTimersByTimeAsync(0);
		expect(registry).toHaveBeenCalledWith(project.id);
		expect(api.get).toHaveBeenCalledTimes(1);
		expect(run.current?.status).toBe('running');
		await vi.advanceTimersByTimeAsync(3000);
		expect(api.get).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(3000);
		expect(run.current?.status).toBe('finished');
		expect(run.live).toBe(false);
		await vi.advanceTimersByTimeAsync(9000);
		expect(api.get).toHaveBeenCalledTimes(3);
	});

	it('stop cancels the run, keeping the cancel’s answer over a poll that was in flight', async () => {
		const { api, registry } = fakeRuns();
		let late: (d: WorkflowRunDetail) => void = () => {};
		let cancelled: (d: WorkflowRunDetail) => void = () => {};
		api.get.mockImplementationOnce(() => new Promise((r) => (late = r))).mockResolvedValue(detail('cancelled'));
		api.cancel.mockImplementation(() => new Promise((r) => (cancelled = r)));
		const run = new EditorRunState({ registry });
		run.started(project, detail('running'));
		const stopping = run.stop();
		// The read from before the cancel answers while the cancel is pending: superseded, it is not applied.
		late(detail('waiting'));
		await vi.advanceTimersByTimeAsync(0);
		expect(run.current?.status).toBe('running');
		cancelled(detail('cancelled'));
		expect(await stopping).toBeNull();
		expect(api.cancel).toHaveBeenCalledWith('r-1');
		expect(run.current?.status).toBe('cancelled');
		expect(run.live).toBe(false);
	});

	it('a refused stop says why; a 409 reads the run again', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValueOnce(detail('running')).mockResolvedValue(detail('finished'));
		api.cancel.mockRejectedValue(new ApiError(409, 'POST x', { detail: 'the run has already ended' } as ConstructorParameters<typeof ApiError>[2]));
		const run = new EditorRunState({ registry });
		run.started(project, detail('running'));
		await vi.advanceTimersByTimeAsync(0);
		expect(await run.stop()).toBe('That run has already ended.');
		expect(run.current?.status).toBe('finished');
		expect(run.stopping).toBe(false);
	});

	it('a failed read says so and keeps the run as last known', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockRejectedValue(new ApiError(500, 'GET x'));
		const run = new EditorRunState({ registry });
		run.started(project, detail('running'));
		await vi.advanceTimersByTimeAsync(0);
		expect(run.error).not.toBe('');
		expect(run.current?.status).toBe('running');
		run.reset();
		expect(run.current).toBeNull();
		await vi.advanceTimersByTimeAsync(9000);
		expect(api.get).toHaveBeenCalledTimes(1);
	});

	it('after dispose, a start that answers late polls nothing', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValue(detail('running'));
		const run = new EditorRunState({ registry });
		run.dispose();
		run.started(project, detail('pending'));
		await run.refresh();
		await vi.advanceTimersByTimeAsync(9000);
		expect(api.get).not.toHaveBeenCalled();
		expect(run.current).toBeNull();
	});

	it('dispose stops a run being polled', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValue(detail('running'));
		const run = new EditorRunState({ registry });
		run.started(project, detail('running'));
		await vi.advanceTimersByTimeAsync(0);
		run.dispose();
		await vi.advanceTimersByTimeAsync(9000);
		expect(api.get).toHaveBeenCalledTimes(1);
	});

	it('answers a waiting gate and reads the run again (IMM-3213)', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValueOnce(detail('waiting')).mockResolvedValue(detail('running'));
		api.answerGate.mockResolvedValue(detail('running'));
		const run = new EditorRunState({ registry });
		run.started(project, detail('waiting'));
		await vi.advanceTimersByTimeAsync(0);
		expect(await run.answer('x-1', { answer_id: 'ok', comment: 'fine' })).toBeNull();
		expect(api.answerGate).toHaveBeenCalledWith('r-1', 'x-1', { answer_id: 'ok', comment: 'fine' });
		expect(api.get).toHaveBeenCalledTimes(2);
		expect(run.current?.status).toBe('running');
	});

	it('a gate answered already (409) says so and reads the run again; another failure says why (IMM-3213)', async () => {
		const { api, registry } = fakeRuns();
		api.get.mockResolvedValueOnce(detail('waiting')).mockResolvedValue(detail('finished'));
		api.answerGate.mockRejectedValueOnce(new ApiError(409, 'POST x')).mockRejectedValueOnce(new ApiError(403, 'POST x'));
		const run = new EditorRunState({ registry });
		run.started(project, detail('waiting'));
		await vi.advanceTimersByTimeAsync(0);
		expect(await run.answer('x-1', { answer_id: 'ok' })).toBe('Already answered.');
		expect(run.current?.status).toBe('finished');
		expect(await run.answer('x-1', { answer_id: 'ok' })).toBe('You do not have permission to answer workflow runs in this project.');
	});

	describe('child runs of for-each bodies (IMM-3229)', () => {
		/** A live top run and a get that answers each id with its status in `status`. */
		function withKids(status: Record<string, WorkflowRunDetail['status']>) {
			const { api, registry } = fakeRuns();
			api.get.mockImplementation(async (id: string) => detail(status[id] ?? 'running', id));
			const run = new EditorRunState({ registry });
			run.started(project, detail('running'));
			const reads = (id: string) => api.get.mock.calls.filter((c) => c[0] === id).length;
			return { api, run, reads };
		}

		it('reads a watched child at once, polls it every 3s while it is live, and stops once it ends', async () => {
			const status: Record<string, WorkflowRunDetail['status']> = { 'k-1': 'running' };
			const { run, reads } = withKids(status);
			run.watch(['k-1']);
			await vi.advanceTimersByTimeAsync(0);
			expect(reads('k-1')).toBe(1);
			expect(run.children['k-1']?.status).toBe('running');
			await vi.advanceTimersByTimeAsync(3000);
			expect(reads('k-1')).toBe(2);
			status['k-1'] = 'finished';
			await vi.advanceTimersByTimeAsync(3000);
			expect(run.children['k-1']?.status).toBe('finished');
			await vi.advanceTimersByTimeAsync(9000);
			expect(reads('k-1')).toBe(3);
		});

		it('polls only the children named last: a switch stops the old one and reads the new; the same list again reads nothing more', async () => {
			const { run, reads } = withKids({});
			run.watch(['k-1']);
			await vi.advanceTimersByTimeAsync(0);
			run.watch(['k-2']);
			run.watch(['k-2']);
			await vi.advanceTimersByTimeAsync(0);
			expect(reads('k-2')).toBe(1);
			await vi.advanceTimersByTimeAsync(6000);
			expect(reads('k-1')).toBe(1);
			expect(reads('k-2')).toBe(3);
			// Kept as last read, so switching back shows it while it is read again.
			expect(run.children['k-1']?.id).toBe('k-1');
			run.watch([]);
			await vi.advanceTimersByTimeAsync(6000);
			expect(reads('k-2')).toBe(3);
		});

		it('skips a tick while a child read is in flight, and drops an answer that comes after a newer one', async () => {
			const { api, run } = withKids({});
			let slow: (d: WorkflowRunDetail) => void = () => {};
			api.get.mockImplementation((id: string) => (id === 'k-1' ? new Promise<WorkflowRunDetail>((r) => (slow = r)) : Promise.resolve(detail('running', id))));
			run.watch(['k-1']);
			await vi.advanceTimersByTimeAsync(9000);
			expect(api.get.mock.calls.filter((c) => c[0] === 'k-1')).toHaveLength(1);
			// An answer to a gate in the child is newer: the slow poll's answer is dropped.
			api.answerGate.mockResolvedValue(detail('finished', 'k-1'));
			api.get.mockImplementation(async (id: string) => detail(id === 'k-1' ? 'finished' : 'running', id));
			expect(await run.answer('x-9', { answer_id: 'ok' }, 'k-1')).toBeNull();
			expect(api.answerGate).toHaveBeenCalledWith('k-1', 'x-9', { answer_id: 'ok' });
			slow(detail('waiting', 'k-1'));
			await vi.advanceTimersByTimeAsync(0);
			expect(run.children['k-1']?.status).toBe('finished');
			expect(run.current?.status).toBe('running');
		});

		it('reset and dispose stop the children and forget them', async () => {
			const { run, reads } = withKids({});
			run.watch(['k-1']);
			await vi.advanceTimersByTimeAsync(0);
			run.dispose();
			expect(run.children).toEqual({});
			run.watch(['k-1']);
			await vi.advanceTimersByTimeAsync(9000);
			expect(reads('k-1')).toBe(1);
		});
	});
});
