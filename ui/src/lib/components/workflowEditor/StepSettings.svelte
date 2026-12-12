<script lang="ts">
	import { getContext, onMount, untrack } from 'svelte';
	import NamePicker from '$lib/components/NamePicker.svelte';
	import { DRIVER_DEFAULTS, overrideBounds } from '$lib/api/resourceLimits';
	import { NO_SETTINGS, type StepSettings } from './flow';
	import { NO_NAMES, settingsProblem, SKILL_AND_PROFILE, STEP_OPTIONS, trimSettings, type StepOptions } from './settings';

	/**
	 * IMM-3243: a prompt step's Settings, opened inline on its card from the card's menu: its skill and profile (picked
	 * from the organization's and the install's, None, or Other for a project's own) and its pod limits, the same
	 * quantities, checks and limits as the classic editor's. A pick saves at once, a typed value when it is left (or on
	 * Enter), each as one undo step; a value the server would refuse is said here and not saved. Esc closes it, leaving
	 * an unsaved value behind. A skill beside a
	 * profile is a warning: it saves, but the run fails, as on the server.
	 */
	let {
		id,
		settings,
		stepTitle,
		onchange,
		onclose
	}: {
		/** The step's id, so two open panels' fields do not share ids. */
		id: string;
		settings: StepSettings | undefined;
		stepTitle: string;
		onchange: (next: StepSettings) => void;
		onclose: () => void;
	} = $props();

	const options = getContext<StepOptions | undefined>(STEP_OPTIONS);
	onMount(() => options?.load());
	const skills = $derived(options?.skills() ?? NO_NAMES);
	const profiles = $derived(options?.profiles() ?? NO_NAMES);
	const ceiling = $derived(options?.ceiling() ?? null);

	const current = $derived(trimSettings({ ...NO_SETTINGS, ...(settings ?? {}) }));
	let draft: StepSettings = $state({ ...NO_SETTINGS });
	// The step's settings as they change (an undo, a save): the fields follow.
	$effect(() => {
		const next = current;
		untrack(() => (draft = { ...next }));
	});

	const problem = $derived(settingsProblem(draft, ceiling));
	const both = $derived(draft.skill.trim() !== '' && draft.profile.trim() !== '');
	const pid = $derived(`settings-${id}`);
	// The most a step may ask for: the server's overrideBounds when the ceiling is readable (the global Admin), else the
	// driver's defaults, which a bare install holds a step to (an image or a ceiling may allow more).
	const bounds = $derived(ceiling ? overrideBounds(ceiling) : null);
	const limitsNote = $derived(
		bounds
			? `Most a step may ask for here: memory limit ${bounds.memory_limit}, memory request ${bounds.memory_request}, ${bounds.cpu_limit} CPU (or the image’s own, when larger).`
			: `The install’s limits apply: by default at most a ${DRIVER_DEFAULTS.memory_limit} memory limit, a ${DRIVER_DEFAULTS.memory_request} memory request and ${DRIVER_DEFAULTS.cpu_limit} CPU, unless the image or the Admin’s ceiling allows more.`
	);
	// The fields' descriptions: the both-names warning and the problem, when shown, and for the limits the rules note.
	const namesDescribed = $derived([both ? `${pid}-both` : '', problem ? `${pid}-error` : ''].filter((x) => x).join(' ') || undefined);
	const limitsDescribed = $derived([`${pid}-note`, problem ? `${pid}-error` : ''].filter((x) => x).join(' '));

	/** Saves the fields when they are valid and differ from the step's. */
	function commit() {
		const next = trimSettings(draft);
		if (settingsProblem(next, ceiling)) return;
		if ((Object.keys(next) as (keyof StepSettings)[]).every((k) => next[k] === current[k])) return;
		onchange(next);
	}

	/** Done saves and closes; a value the server would refuse keeps the panel open, saying why. */
	function done() {
		commit();
		if (!problem) onclose();
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			onclose();
		} else if (e.key === 'Enter' && e.target instanceof HTMLInputElement) {
			e.preventDefault();
			commit();
		}
	}
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div class="settings" role="group" aria-label="Settings of {stepTitle}" data-testid="step-settings" onchange={commit} onkeydown={key}>
	<div class="field">
		<label for="{pid}-skill">Skill</label>
		<NamePicker id="{pid}-skill" label="Skill" bind:value={draft.skill} names={skills.names} status={skills.status} complete={skills.complete} resetKey={id} describedby={namesDescribed} />
	</div>
	<div class="field">
		<label for="{pid}-profile">Profile</label>
		<NamePicker id="{pid}-profile" label="Profile" bind:value={draft.profile} names={profiles.names} status={profiles.status} complete={profiles.complete} resetKey={id} describedby={namesDescribed} />
	</div>
	{#if both}<p class="warning" id="{pid}-both" role="alert" data-testid="settings-both">{SKILL_AND_PROFILE}</p>{/if}
	<div class="limits">
		<div class="field">
			<label for="{pid}-cpu">CPU limit</label>
			<input id="{pid}-cpu" type="text" bind:value={draft.cpu_limit} placeholder="e.g. 2 or 1500m" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby={limitsDescribed} />
		</div>
		<div class="field">
			<label for="{pid}-memory">Memory limit</label>
			<input id="{pid}-memory" type="text" bind:value={draft.memory_limit} placeholder="e.g. 4Gi" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby={limitsDescribed} />
		</div>
		<div class="field">
			<label for="{pid}-request">Memory request</label>
			<input id="{pid}-request" type="text" bind:value={draft.memory_request} placeholder="e.g. 1Gi" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby={limitsDescribed} />
		</div>
	</div>
	<p class="note" id="{pid}-note">Empty inherits from the profile, then the image. {limitsNote} The request may not be over the limit.</p>
	{#if problem}<p class="error" id="{pid}-error" role="alert" data-testid="settings-error">Not saved: {problem}</p>{/if}
	<button type="button" class="done" onclick={done}>Done</button>
</div>

<style>
	.settings {
		display: grid;
		gap: var(--space-xxs);
		padding-top: var(--space-xxs);
		border-top: 1px solid var(--divider);
		font-size: var(--text-s);
	}

	.field {
		display: grid;
		gap: 0.125rem;
		min-width: 0;
	}

	.field label {
		color: var(--ink-dim);
	}

	.field :global(select),
	.field input {
		min-width: 0;
		max-width: 100%;
		font: inherit;
	}

	.field input {
		font-family: var(--font-mono);
	}

	.limits {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(6rem, 1fr));
		gap: var(--space-xxs);
	}

	.note {
		margin: 0;
		color: var(--ink-dim);
	}

	.warning {
		margin: 0;
		color: var(--tone-amber);
	}

	.error {
		margin: 0;
		color: var(--red);
	}

	.done {
		justify-self: end;
		min-height: 2rem;
		padding: 0.125rem 0.5625rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.done:hover,
	.done:focus-visible {
		background: var(--hover);
	}

	@media (pointer: coarse) {
		.done {
			min-height: var(--touch, 44px);
		}

		.field :global(select),
		.field input {
			min-height: var(--touch, 44px);
		}
	}
</style>
