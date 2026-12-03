<script lang="ts">
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import ProjectProfiles from '$lib/components/ProjectProfiles.svelte';

	/**
	 * An organization's profiles (IMM-2894, epic IMM-2889): the named sub-agent
	 * profiles every project of the organization inherits. For whoever holds
	 * OrganizationProfiles (an Organization Admin or Owner); /me only decides what
	 * to show, the API decides and a refusal is shown as it comes. The list is the
	 * project tab's component over the organization's routes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canManageProfiles(ctx.org.id));
</script>

{#if !allowed}
	<p role="alert">Changing an organization’s profiles needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<ProjectProfiles scope={{ tier: 'organization', id: org.id }} canManage={true} />
	{/key}
{/if}
