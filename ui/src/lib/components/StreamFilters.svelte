<script lang="ts">
	import { onMount } from 'svelte';
	import { getMySettings, patchMySettings, problemText, ApiError, type DisplaySettings } from '$lib/api';
	import { DEFAULT_DISPLAY, DISPLAY_KEYS, type DisplayKey } from '$lib/displayFilter';

	/**
	 * The signed-in user's show or hide switches for the session log
	 * (IMM-2013, docs/user-settings.md). Reads the settings on mount and binds
	 * them to `display`, null until they arrive (the log then shows the
	 * defaults, Lifecycle off). A change applies at once and is
	 * saved with PATCH; a failed save puts that switch back.
	 */
	let {
		display = $bindable(null),
		loadFailed = $bindable(false)
	}: {
		display: DisplaySettings | null;
		/** The settings could not be read (the defaults show), so a closed dialog's opener can say so (IMM-2490). */
		loadFailed?: boolean;
	} = $props();

	let error: string | null = $state(null);
	// Bumped by every save, so an older answer cannot overwrite a newer switch.
	let latest = 0;

	function describe(e: unknown, fallback: string): string {
		if (e instanceof ApiError) return problemText(e.problem) || e.message;
		return fallback;
	}

	onMount(async () => {
		// The old "One row per tool call" choice (IMM-2571) is gone: folding is always on. Drop its leftover key, once.
		try {
			localStorage.removeItem('huddle.foldToolCalls');
		} catch {
			/* no storage: nothing to drop */
		}
		try {
			const s = await getMySettings();
			// A switch flipped before the read answered wins over the read.
			if (latest === 0) display = s.display;
		} catch (e) {
			loadFailed = true;
			error = describe(e, 'Could not load your display settings; the defaults are shown.');
		}
	});

	async function toggle(key: DisplayKey, show: boolean) {
		display = { ...(display ?? DEFAULT_DISPLAY), [key]: show };
		error = null;
		const mine = ++latest;
		try {
			const s = await patchMySettings(undefined, { display: { [key]: show } });
			if (mine === latest) display = s.display;
		} catch (e) {
			// Put back only this switch, and only if nothing flipped it since.
			if (display && display[key] === show) display = { ...display, [key]: !show };
			error = describe(e, 'Could not save your display settings. Please try again.');
		}
	}
</script>

<fieldset class="filters">
	<legend>Show</legend>
	{#each DISPLAY_KEYS as d (d.key)}
		<label class="filter">
			<input
				type="checkbox"
				name={d.key}
				checked={(display ?? DEFAULT_DISPLAY)[d.key]}
				onchange={(e) => toggle(d.key, e.currentTarget.checked)}
			/>
			{d.label}
		</label>
	{/each}
	<span class="dim">Your own messages, questions and waiting permission prompts always show.</span>
</fieldset>
{#if error}<p class="error" role="alert">{error}</p>{/if}

<style>
	.filters {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs) var(--space-m);
		margin: 0 0 var(--space-s);
		padding: 0;
		border: none;
		font-size: var(--text-s);
	}

	legend {
		float: left;
		padding: 0;
		margin-right: var(--space-xs);
		font-weight: var(--font-semibold);
	}

	.filter {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xxs);
		min-height: 2.75rem;
		cursor: pointer;
	}

	.filter input {
		width: 1.1rem;
		height: 1.1rem;
		margin: 0;
	}

	.dim {
		color: var(--ink-dim);
	}

	.error {
		color: var(--red);
		font-size: var(--text-s);
	}
</style>
