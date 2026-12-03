<script lang="ts">
	import { onMount } from 'svelte';
	import { getMySettings, patchMySettings } from '$lib/api';

	/**
	 * "Launch my sessions on my subscription by default" (IMM-2959): the personal setting under Account, Subscriptions.
	 * Off until the user turns it on. With it on, and a default subscription that is signed in and allowed in the
	 * project, New Session starts on that subscription ahead of the project, organization and install defaults. It
	 * saves on change, and shows the stored value again if the save fails.
	 */
	let on = $state(false);
	let loaded = $state(false);
	let saving = $state(false);
	let error: string | null = $state(null);

	onMount(async () => {
		try {
			on = (await getMySettings()).launch_on_subscription;
			loaded = true;
		} catch {
			error = 'Could not load this setting. Please try again.';
		}
	});

	async function change(box: HTMLInputElement) {
		const next = box.checked;
		saving = true;
		error = null;
		try {
			on = (await patchMySettings(undefined, { launch_on_subscription: next })).launch_on_subscription;
		} catch {
			error = 'Could not save this setting. Please try again.';
		} finally {
			// The box was toggled by the click: show what is stored, whether the save worked or not.
			box.checked = on;
			saving = false;
		}
	}
</script>

<section class="setting" aria-label="Launch default">
	<label class="row">
		<input type="checkbox" checked={on} disabled={!loaded || saving} onchange={(e) => void change(e.currentTarget)} />
		<span>Launch my sessions on my subscription by default</span>
	</label>
	<p class="dim">
		Uses your default subscription, when it is signed in and the project allows Anthropic. Otherwise the project's default applies. You can still pick
		another provider for any session.
	</p>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</section>

<style>
	.setting {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.row {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: var(--touch, 44px);
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.error {
		color: var(--red);
	}
</style>
