<script lang="ts">
	import { untrack } from 'svelte';
	import type { Project } from '$lib/api';
	import NewSessionForm from '$lib/components/NewSessionForm.svelte';
	import OrgFilter from '$lib/components/OrgFilter.svelte';

	/**
	 * The New session page's organization link and form (IMM-2756). The link picks the one organization the new
	 * session is created in, and so the projects offered. It has no "All Organizations", it starts at the main menu's
	 * organization every time the page opens (the pick is local to this component, not stored, so the Projects page's
	 * stored view filter has no effect here and this has none there), and it never changes the main menu's organization.
	 * A pick the main menu's organization moved away from is void.
	 */
	let {
		projects,
		organizations,
		currentID,
		meID,
		preselect = '',
		defaultProject = '',
		onpreselected,
		onstarted
	}: {
		projects: readonly Project[];
		/** The organizations the user belongs to. */
		organizations: readonly { id: string; name: string; personal?: boolean; created_by?: string }[];
		/** The main menu's organization, or null while none is selected. */
		currentID: string | null;
		meID?: string;
		/** See NewSessionForm (IMM-2795). */
		preselect?: string;
		defaultProject?: string;
		onpreselected?: () => void;
		onstarted: (id: string, project: Project) => void;
	} = $props();

	let pick = $state<{ id: string } | null>(null);
	// A change of the main menu's organization voids the pick for good, so A to B to A does not bring it back.
	$effect.pre(() => {
		void currentID;
		untrack(() => (pick = null));
	});
	const orgID = $derived.by(() => {
		const p = pick;
		return p ? p.id : currentID;
	});
	const organization = $derived(organizations.find((o) => o.id === orgID) ?? null);
</script>

{#if orgID}
	<OrgFilter {organizations} value={orgID} allowAll={false} onchange={(v) => (pick = { id: v })} />
{/if}
<NewSessionForm {projects} {organization} {meID} {preselect} {defaultProject} {onpreselected} {onstarted} />
