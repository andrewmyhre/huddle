<script lang="ts">
	import { onMount } from 'svelte';
	import { getMe, type Me } from '$lib/api';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import OrgMenuPane from './OrgMenuPane.svelte';

	/**
	 * The project pages' (/projects, /projects/<slug>) place in the Organizations section (IMM-2941): the section's
	 * menu for the selected organization, with Projects the open entry. Projects pages live under Organizations
	 * (owner decision) but keep their addresses: they are too large to move without losing what their URLs carry
	 * (?edit, ?new, ?tab, the project's own path). With no organization selected there is no menu to show.
	 */
	let me = $state<Me | null>(null);
	onMount(() => {
		getMe()
			.then((m) => (me = m))
			.catch(() => (me = null));
	});
</script>

{#if orgSelection.selected}<OrgMenuPane org={orgSelection.selected} {me} current="projects" />{/if}
