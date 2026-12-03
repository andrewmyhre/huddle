<script lang="ts">
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import ProjectSkills from '$lib/components/ProjectSkills.svelte';

	/**
	 * An organization's skills (IMM-2880, epic IMM-2875): the skills every project
	 * of the organization inherits. For whoever holds OrganizationSkills (an
	 * Organization Admin or Owner); /me only decides what to show, the API decides
	 * and a refusal is shown as it comes. The list is the project tab's component
	 * over the organization's routes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canManageSkills(ctx.org.id));
</script>

{#if !allowed}
	<p role="alert">Changing an organization’s skills needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<ProjectSkills scope={{ tier: 'organization', id: org.id }} canManage={true} />
	{/key}
{/if}
