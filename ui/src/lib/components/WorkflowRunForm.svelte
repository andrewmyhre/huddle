<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { RUN_MODE_NAMES } from '$lib/components/RunModeChip.svelte';
	import { ApiError, getProjectPermissionMode, problemText, type PermissionMode } from '$lib/api';
	import { workflowRunErrorText, workflowRunsRegistry, type ProjectWorkflow, type WorkflowRunDetail } from '$lib/api/workflowRuns';

	/**
	 * The form that starts a run (IMM-3036): a field for each input the workflow declares, required ones marked.
	 * Start calls the API; a refusal (422: a missing input, or the warning that stops the workflow) stays in the
	 * form in the server's words so the person can fix it or give up.
	 * IMM-3212: the editor's Run sets `requireInputs` (Start waits for every required input) and `beforeStart` (its
	 * save queue flushed first: a reason back means no start, and the reason is shown).
	 * IMM-3236: a Permission mode choice under the inputs. Its first option is the project default, named when the
	 * caller may read it (`canReadMode`, PermissionRules: Read); Auto-accept edits and Auto are offered disabled, with
	 * the reason, to a caller without PermissionRules: Create (`canChooseMode`). `permission_mode` is sent only when
	 * something other than the default is picked, and a 403 shows in the server's words.
	 */
	let {
		projectID,
		workflow,
		onstarted,
		oncancel,
		requireInputs = false,
		beforeStart,
		canReadMode = false,
		canChooseMode = false
	}: {
		projectID: string;
		workflow: ProjectWorkflow;
		onstarted: (run: WorkflowRunDetail) => void;
		oncancel: () => void;
		requireInputs?: boolean;
		beforeStart?: () => Promise<string | null>;
		canReadMode?: boolean;
		canChooseMode?: boolean;
	} = $props();

	const uid = $props.id();
	/** IMM-3236: '' is the project default (nothing sent). */
	let mode: PermissionMode | '' = $state('');
	let projectDefault: PermissionMode | null = $state(null);
	onMount(async () => {
		if (!canReadMode) return;
		try {
			projectDefault = (await getProjectPermissionMode(undefined, projectID)).mode;
		} catch {
			// Unreadable: the option just says "Project default".
		}
	});
	const NEEDS_RIGHT = 'Needs the right to add always-allow rules';

	const declared = $derived(workflow.inputs ?? []);
	let values: Record<string, string> = $state({});
	let busy = $state(false);
	let error: string | null = $state(null);
	/** IMM-3212: a required input still blank (only when `requireInputs`). */
	const missing = $derived(requireInputs && declared.some((i) => i.required && (values[i.name] ?? '').trim() === ''));

	async function start() {
		// IMM-3212: a second click before the button shows busy starts nothing more.
		if (busy) return;
		busy = true;
		error = null;
		try {
			if (beforeStart) {
				const why = await beforeStart();
				if (why !== null) {
					error = `The run was not started: the workflow's edits are not saved. ${why}`;
					return;
				}
			}
			// A blank optional input is left out, as a person who skipped it.
			const given: Record<string, string> = {};
			for (const i of declared) if ((values[i.name] ?? '') !== '') given[i.name] = values[i.name];
			const registry = workflowRunsRegistry(projectID);
			onstarted(await (mode === '' ? registry.start(workflow.id, given) : registry.start(workflow.id, given, { permissionMode: mode })));
		} catch (e) {
			// IMM-3236: a 403 with the server's reason (a mode the person may not choose) is shown in its words.
			const why = e instanceof ApiError && e.status === 403 ? problemText(e.problem) : '';
			error = why !== '' ? `That run was not started: ${why}` : workflowRunErrorText(e, 'start');
		} finally {
			busy = false;
		}
	}
</script>

<ConfirmDialog title="Run {workflow.name}" confirmLabel="Start run" busyLabel="Starting…" danger={false} {busy} confirmDisabled={missing} {oncancel} onconfirm={start}>
	{#if declared.length === 0}<p>This workflow takes no inputs.</p>{/if}
	{#each declared as i (i.name)}
		<label class="field">
			<span>{i.label}{#if i.required}<span class="req"> (required)</span>{/if}</span>
			<input type="text" bind:value={values[i.name]} required={i.required} aria-required={i.required} aria-describedby={i.description ? `run-input-${i.name}` : undefined} />
			{#if i.description}<small id="run-input-{i.name}">{i.description}</small>{/if}
		</label>
	{/each}
	<div class="field">
		<label for="{uid}-mode">Permission mode</label>
		<select id="{uid}-mode" value={mode} onchange={(e) => (mode = e.currentTarget.value as PermissionMode | '')} aria-describedby="{uid}-mode-says">
			<option value="">{projectDefault ? `Project default (${RUN_MODE_NAMES[projectDefault]})` : 'Project default'}</option>
			<option value="ask">Ask: every tool call waits for a person</option>
			<option value="accept_edits" disabled={!canChooseMode}>Auto-accept edits{canChooseMode ? ': file edits in the working directory run without a prompt' : ` (${NEEDS_RIGHT})`}</option>
			<option value="auto" disabled={!canChooseMode}>Auto{canChooseMode ? ': every tool call is allowed at once' : ` (${NEEDS_RIGHT})`}</option>
		</select>
		<small id="{uid}-mode-says" data-testid="run-mode-says"
			>{#if mode === 'auto'}Every step session allows each tool call its agent asks for, with no prompt, including commands and file changes.{:else if !canChooseMode}Auto-accept edits and Auto: {NEEDS_RIGHT.toLowerCase()} in this project.{:else}Every step session of the run starts in this mode.{/if}</small
		>
	</div>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</ConfirmDialog>

<style>
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		margin-bottom: var(--space-s, 0.5rem);
	}
	.field input,
	.field select {
		min-height: 44px;
		min-width: 0;
	}
	.req,
	small {
		color: var(--ink-dim);
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
</style>
