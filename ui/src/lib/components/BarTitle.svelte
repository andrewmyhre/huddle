<script lang="ts">
	import type { Snippet } from 'svelte';
	import { barTitle } from '$lib/barTitle.svelte';

	/** Puts `children` in the shell's phone bar, beside the menu button, while mounted (IMM-3065). Draws nothing here.
	 *  Like `<LeftPane>`, the snippet is drawn inside the shell, so it reaches the page's variables by closure. */
	let { children }: { children: Snippet<[]> } = $props();

	$effect(() => barTitle.register(children));
</script>
