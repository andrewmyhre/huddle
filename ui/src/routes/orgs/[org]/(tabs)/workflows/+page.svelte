<script lang="ts">
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import { organizationHref } from '$lib/routing';
	import OrgWorkflows from '$lib/components/OrgWorkflows.svelte';

	/**
	 * An organization's workflows (IMM-2028, epic IMM-1997). Reading needs
	 * Workflows: Read in the organization; adding, editing and deleting need
	 * Workflows: Create, Patch and Delete, a Workflow Manager or Owner. /me only
	 * decides what to show, the API decides and a refusal is shown as it comes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const access = $derived(organizationAccess(ctx.me));
	const canRead = $derived(access.canReadWorkflows(ctx.org.id));
	const canManage = $derived(access.canManageWorkflows(ctx.org.id));
</script>

{#if !canRead}
	<p role="alert">Seeing an organization’s workflows needs a Workflow Manager, Organization Manager, Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<OrgWorkflows orgID={org.id} hrefFor={(id) => `${organizationHref(org)}/workflows/${id}/editor`} {canManage} />
	{/key}
{/if}
