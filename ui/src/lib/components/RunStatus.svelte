<script lang="ts">
	import { untrack } from 'svelte';
	import { toolRunText } from '$lib/displayFilter';

	/** The hidden polite status of a run line (IMM-3105). Empty when it mounts, so a run already finished when history loads is not announced; reads "Ran N tools" when a run it watched ends. */
	let { running, tools }: { running: boolean; tools: number } = $props();
	let text = $state('');
	let was = untrack(() => running);
	$effect(() => {
		const now = running;
		const n = tools;
		if (was && !now && n > 0) text = toolRunText(n, false);
		else if (now) text = '';
		was = now;
	});
</script>

<span class="visually-hidden" role="status" data-testid="run-status">{text}</span>
