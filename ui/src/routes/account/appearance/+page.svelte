<script lang="ts">
	import { ApiError, problemText } from '$lib/api';
	import { themeStore } from '$lib/theme.svelte';
	import { THEMES, type Theme } from '$lib/theme';

	/**
	 * The signed-in user's own appearance settings (IMM-2710), Account > Appearance since IMM-2941 (it was /settings, which is the Settings section now and redirects here for anyone who is not the Admin). Today one: the colour theme, System (follow the device), Light or
	 * Dark. Choosing applies at once, with no reload, and is saved to the server so it follows the user to their other
	 * devices; a failed save puts the previous theme back and says so. The session log's filters have their own dialog
	 * in the session view.
	 */
	const LABELS: Record<Theme, string> = { system: 'System', light: 'Light', dark: 'Dark' };
	const HINTS: Record<Theme, string> = { system: 'Follow this device', light: 'Always light', dark: 'Always dark' };

	// The layout loads the stored theme on every page (+layout.svelte), so this page only shows and changes it.
	let error = $state<string | null>(null);

	async function choose(theme: Theme) {
		error = null;
		try {
			await themeStore.set(theme);
		} catch (e) {
			error = e instanceof ApiError ? problemText(e.problem) || 'Could not save your theme. Please try again.' : 'Could not save your theme. Please try again.';
		}
	}
</script>

<div class="stack">
	<header>
		<h1>Appearance</h1>
	</header>
	<section aria-labelledby="theme-title">
		<h2 id="theme-title">Light or dark</h2>
		<p class="lede">System follows this device's light or dark setting. Your choice is saved to your account and applies on every device you sign in on.</p>
		<div class="choices" role="radiogroup" aria-labelledby="theme-title">
			{#each THEMES as t (t)}
				<label class="choice" class:selected={themeStore.current === t}>
					<input type="radio" name="theme" value={t} checked={themeStore.current === t} onchange={() => choose(t)} />
					<span class="name">{LABELS[t]}</span>
					<span class="hint">{HINTS[t]}</span>
				</label>
			{/each}
		</div>
		{#if error}
			<p class="error" role="alert">{error}</p>
		{:else if themeStore.saving}
			<p class="lede" role="status">Saving…</p>
		{/if}
	</section>
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
	}
	h2 {
		margin: 0 0 var(--space-xs);
	}
	.lede {
		color: var(--ink-dim);
		margin: 0 0 var(--space-m);
	}
	.error {
		color: var(--red);
	}
	.choices {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: var(--space-s);
		max-width: 32rem;
	}
	.choice {
		position: relative;
		display: grid;
		align-content: center;
		justify-items: center;
		gap: 0;
		min-height: var(--touch);
		padding: var(--space-xs) var(--space-s);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-s);
		background: var(--surface);
		color: var(--ink);
		text-align: center;
		cursor: pointer;
	}
	.choice:hover {
		background: var(--hover);
	}
	.choice.selected {
		border-color: var(--accent-text);
		box-shadow: inset 0 0 0 1px var(--accent-text);
		background: var(--surface-raised);
	}
	.choice:has(input:focus-visible) {
		outline: 2px solid var(--focus-ring);
		outline-offset: 2px;
	}
	/* The native radio is the control for keyboard and screen readers; the whole label is the 44px target. */
	.choice input {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		margin: 0;
		opacity: 0;
		cursor: pointer;
	}
	.name {
		font-weight: var(--font-semibold);
	}
	.hint {
		color: var(--ink-dim);
		font-size: var(--text-s);
	}
</style>
