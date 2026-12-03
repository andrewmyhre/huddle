<script lang="ts">
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import ProjectPermissionRules from '$lib/components/ProjectPermissionRules.svelte';
	import DefaultPermissionMode from '$lib/components/DefaultPermissionMode.svelte';

	/**
	 * An organization's always-allow rules (IMM-2908, epic IMM-2903): the rules
	 * every project of the organization inherits. For whoever holds
	 * OrganizationPermissionRules (an Organization Admin or Owner); /me only
	 * decides what to show, the API decides and a refusal is shown as it comes.
	 * The list and add form are the project tab's component over the
	 * organization's routes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canManagePermissionRules(ctx.org.id));
</script>

{#if !allowed}
	<p role="alert">Changing an organization’s permission rules needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<DefaultPermissionMode scope={{ tier: 'organization', id: org.id }} />
		<ProjectPermissionRules scope={{ tier: 'organization', id: org.id }} />
	{/key}
{/if}
