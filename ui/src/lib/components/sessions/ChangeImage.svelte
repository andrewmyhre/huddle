<script lang="ts">
	import { tick } from 'svelte';
	import type { ProjectImages } from '$lib/api';
	import { STOCK_IMAGE_ID } from '$lib/api';
	import { choicesFailure } from '$lib/requestActions';
	import ChangeMenu from './ChangeMenu.svelte';
	import { launchChangeable, runningTurnID, sessionImage, type Conv } from './sessionState';
	import type { SessionController } from './sessionController.svelte';

	/**
	 * Change image (IMM-2780), a small text link under the message input (IMM-2790; the Context dialog only shows
	 * the image): its text is the current image, and it opens a menu of the images the project allows, the current
	 * one marked. The server restarts a running session onto the choice, keeping its
	 * history and permission mode, and a stream notice records the change. While a turn runs a pick asks first,
	 * since the restart ends that turn and any sub-agent running with it. Not offered for a single-reply session or
	 * one that has ended. The same shape as Change model.
	 */
	let {
		ctrl,
		s
	}: {
		ctrl: Pick<SessionController, 'imageChoices' | 'imageOf' | 'changeImage' | 'changingImage' | 'imageError'>;
		s: Conv;
	} = $props();

	let choices: ProjectImages | null = $state(null);
	let loadError: string | null = $state(null);
	let loading = $state(false);
	let pending = $state('');
	let asking = $state(false);

	const changeable = $derived(launchChangeable(s));
	// A session from before images could be chosen has no image_id and runs the stock image.
	const currentID = $derived(s.session.image_id || STOCK_IMAGE_ID);
	// The allowed images, plus the session's own when the project no longer allows it, so the picker reads true.
	const options = $derived.by(() => {
		const list = (choices?.images ?? []).map((i) => ({ value: i.id, label: i.name, current: i.id === currentID }));
		if (choices && !list.some((o) => o.current)) list.unshift({ value: currentID, label: 'An image no longer allowed', current: true });
		return list;
	});
	const turnRunning = $derived(runningTurnID(s) !== '' || s.session.status === 'running' || s.session.status === 'queued');
	let confirmBox: HTMLElement | undefined = $state();
	const label = $derived(sessionImage(s.session, (id) => ctrl.imageOf(id) ?? choices?.images.find((i) => i.id === id)).name);

	// Read on each open of the menu, so an image the project allowed since shows without a reload.
	function read() {
		if (loading) return;
		loading = true;
		ctrl
			.imageChoices()
			.then((c) => {
				choices = c;
				loadError = null;
			})
			.catch((e) => (loadError = choicesFailure(e)))
			.finally(() => (loading = false));
	}

	async function apply() {
		asking = false;
		const id = pending;
		pending = '';
		if (id) await ctrl.changeImage(id);
	}
	function pick(value: string) {
		pending = value;
		if (turnRunning) {
			asking = true;
			void tick().then(() => confirmBox?.focus());
		} else void apply();
	}
</script>

{#if changeable}
	<span class="change" data-testid="change-image">
		<ChangeMenu
			testid="image"
			{label}
			menuLabel="Change image"
			{options}
			{loading}
			failure={loadError}
			busy={ctrl.changingImage}
			onopen={read}
			onpick={pick}
		/>
	</span>
	{#if asking}
		<div class="confirm" role="group" aria-label="Change the image?" tabindex="-1" bind:this={confirmBox}>
			<p class="ask">This ends the current turn and any running sub-agents. The history stays and nothing runs until your next message.</p>
			<button type="button" class="button danger" data-testid="image-yes" onclick={apply}>Change image</button>
			<button type="button" class="button" data-testid="image-keep" onclick={() => ((asking = false), (pending = ''))}>Keep running</button>
		</div>
	{/if}
	{#if ctrl.imageError}<p class="error note" role="alert" data-testid="image-error">{ctrl.imageError}</p>{/if}
{/if}

<style>
	.change {
		display: inline-flex;
		min-width: 0;
		max-width: 100%;
	}

	.note,
	.confirm {
		flex: 1 1 100%;
		order: 10;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}

	.ask {
		flex: 1 1 100%;
		margin: 0;
		font-weight: 600;
	}

	p {
		margin: 0;
	}

	.error {
		color: var(--red);
		font-size: var(--text-s, 0.85rem);
	}

	.button {
		min-height: var(--touch, 44px);
		font: inherit;
		padding: 0 1rem;
		border: var(--edge-control) solid var(--border);
		border-radius: calc(var(--radius-s) * 0.7);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button.danger {
		color: var(--red);
		border-color: currentColor;
	}
</style>
