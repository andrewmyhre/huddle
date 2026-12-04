<script lang="ts">
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import OrgIntegrations from '$lib/components/OrgIntegrations.svelte';

	/**
	 * An organization's integrations (IMM-2999, epic IMM-2989): install, edit and
	 * remove the services its projects connect to. For whoever holds
	 * OrganizationIntegrations (an Organization Admin or Owner); /me only decides
	 * what to show, the API decides and a refusal is shown as it comes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canManageIntegrations(ctx.org.id));
</script>

{#if !allowed}
	<p role="alert">Changing an organization’s integrations needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<OrgIntegrations orgID={org.id} orgName={org.name} />
	{/key}
{/if}
