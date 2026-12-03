<script lang="ts">
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import { organizationHref } from '$lib/routing';
	import { parseMcpCallback, withoutMcpCallback } from '$lib/mcpCallback';
	import ProjectMcpServers from '$lib/components/ProjectMcpServers.svelte';

	/**
	 * An organization's MCP servers (IMM-2745, epic IMM-2724, tier routes
	 * IMM-2742): the servers every project of the organization inherits. For
	 * whoever holds OrganizationMCPServers (an Organization Admin or Owner);
	 * /me only decides what to show, the API decides and a refusal is shown as
	 * it comes. The list is the project tab's component over the organization's
	 * registry, so the connect dialog says every member of the organization will
	 * act as the connecting person, in every project.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canManageMcp(ctx.org.id));
	// What the sign-in's callback sent the browser back with (the Details page forwards it here).
	const callback = $derived(parseMcpCallback(page.url.searchParams));
</script>

{#if !allowed}
	<p role="alert">Changing an organization’s MCP servers needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<ProjectMcpServers
			scope={{ tier: 'organization', id: org.id }}
			canManage={true}
			{callback}
			onCallbackHandled={() =>
				goto(`${organizationHref(org)}/mcp-servers?${withoutMcpCallback(page.url.searchParams).toString()}`.replace(/\?$/, ''), {
					replaceState: true
				})}
		/>
	{/key}
{/if}
