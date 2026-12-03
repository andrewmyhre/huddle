<script lang="ts">
	import { copyText } from '$lib/clipboard';

	/** What the button copies (the block's full text) and its accessible name ("Copy output"). */
	let { text, label }: { text: string; label: string } = $props();

	const CONFIRM_MS = 2000;
	let status = $state<'' | 'copied' | 'refused' | 'unavailable'>('');
	let gone = false;
	let timer: ReturnType<typeof setTimeout> | undefined;

	async function copy() {
		const result = await copyText(text);
		if (gone) return;
		status = result === 'ok' ? 'copied' : result;
		clearTimeout(timer);
		timer = setTimeout(() => (status = ''), CONFIRM_MS);
	}

	$effect(() => () => {
		gone = true;
		clearTimeout(timer);
	});
</script>

<div class="copyrow">
	<span class="copystatus" class:failed={status === 'refused' || status === 'unavailable'} aria-live="polite">
		{#if status === 'copied'}Copied{:else if status === 'refused'}Could not copy. Your browser refused clipboard access.{:else if status === 'unavailable'}Clipboard is not available here.{/if}
	</span>
	<button type="button" class="copybtn" aria-label={label} onclick={copy}>Copy</button>
</div>

<style>
	.copyrow {
		display: flex;
		justify-content: flex-end;
		align-items: center;
		flex-wrap: wrap;
		gap: 0 0.5rem;
		font-size: 0.75rem;
		min-height: 1.4rem;
	}

	.copystatus {
		color: var(--ink-dim);
	}

	.copystatus.failed {
		color: var(--tone-red);
	}

	.copybtn {
		position: relative;
		font: inherit;
		padding: 0.05rem 0.45rem;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xxs);
		background: var(--surface);
		color: var(--tone-blue);
		cursor: pointer;
	}

	.copybtn:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 2px;
	}

	@media (max-width: 640px) {
		/* A small visual, a 44px target: the extent is a pseudo-element that takes no layout space. */
		.copybtn::after {
			content: '';
			position: absolute;
			left: 50%;
			top: 50%;
			width: max(100%, var(--touch, 44px));
			height: var(--touch, 44px);
			transform: translate(-50%, -50%);
		}
	}

	@media (forced-colors: active) {
		.copybtn {
			border: 1px solid;
		}

		.copybtn:focus-visible {
			outline: 2px solid;
		}
	}
</style>
