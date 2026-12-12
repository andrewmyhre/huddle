import { describe, expect, it } from 'vitest';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import { workflowStepsServer } from './workflowStepsServer';

// IMM-3236: the fake server's run start takes a permission mode as server/workflow_runs.go does.
const plan = { id: 'a', name: 'Plan', position: 0, prompt: 'Plan it' } as unknown as WorkflowStep;
const withMode = (permissionMode: string) => ({ permissionMode }) as never;

describe('workflowStepsServer runs.start permission_mode (IMM-3236)', () => {
	it('echoes the mode in the run read, null when none is named', async () => {
		const server = workflowStepsServer([plan], []);
		const auto = await server.runs.start('w-1', {}, withMode('auto'));
		expect(auto.permission_mode).toBe('auto');
		expect((await server.runs.get(auto.id)).permission_mode).toBe('auto');
		expect((await server.runs.start('w-1', {})).permission_mode).toBeNull();
		expect(server.calls.filter((c) => c[0] === 'run-start')).toEqual([
			['run-start', 'w-1', {}, 'auto'],
			['run-start', 'w-1', {}]
		]);
	});

	it('refuses a mode other than ask, accept_edits or auto with a 422 in the server’s words', async () => {
		const server = workflowStepsServer([plan], []);
		await expect(server.runs.start('w-1', {}, withMode('yolo'))).rejects.toMatchObject({ status: 422, problem: { detail: 'permission_mode must be ask, accept_edits or auto' } });
		expect(server.runIds()).toEqual([]);
	});

	it('IMM-3242: takes an empty mode as the project default, read as null', async () => {
		const server = workflowStepsServer([plan], []);
		const run = await server.runs.start('w-1', {}, withMode(''));
		expect(run.permission_mode).toBeNull();
		expect((await server.runs.get(run.id)).permission_mode).toBeNull();
	});

	it('IMM-3242: without PermissionRules: Create, refuses accept_edits and auto with the server’s 403, and takes ask', async () => {
		const server = workflowStepsServer([plan], [], [], { canCreatePermissionRules: false });
		for (const mode of ['auto', 'accept_edits']) {
			await expect(server.runs.start('w-1', {}, withMode(mode))).rejects.toMatchObject({
				status: 403,
				problem: { detail: 'starting a workflow run in Auto or Auto-accept edits needs PermissionRules: Create in the project, as turning that mode on for a session does' }
			});
		}
		expect(server.runIds()).toEqual([]);
		expect((await server.runs.start('w-1', {}, withMode('ask'))).permission_mode).toBe('ask');
	});
});
