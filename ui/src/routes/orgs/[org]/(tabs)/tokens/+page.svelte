<script lang="ts">
	import { canManageOrganizationTokens } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import ProjectTokens from '$lib/components/ProjectTokens.svelte';
	import TokenRotateAction from '$lib/components/TokenRotateAction.svelte';

	/**
	 * An organization's API tokens (IMM-2843, epic IMM-2836): create one (a
	 * preset or a custom set, optionally with Projects: Create), see its secret
	 * once, list and revoke. For whoever holds Organizations: Patch in the
	 * organization (an Organization Admin or Owner); /me only decides what to
	 * show, the API decides and a refusal is shown as it comes. The form is the
	 * project Tokens section's, in its organization scope.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(canManageOrganizationTokens(ctx.me, ctx.org.id));
</script>

{#if !allowed}
	<p role="alert">Managing an organization’s tokens needs an Organization Admin or Owner.</p>
{:else}
	{#key org.id}
		<ProjectTokens scope="organization" organizationID={org.id}>
			{#snippet rowActions(t, actions)}
				<TokenRotateAction token={t} rotate={actions.rotate} busy={actions.busy} />
			{/snippet}
		</ProjectTokens>
	{/key}
{/if}
