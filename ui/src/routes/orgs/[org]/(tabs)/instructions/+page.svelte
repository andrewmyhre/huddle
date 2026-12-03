<script lang="ts">
	import { getOrganizationInstructions, setOrganizationInstructions, organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import InstructionsEditor from '$lib/components/InstructionsEditor.svelte';

	/**
	 * An organization's agent instructions (IMM-2567): text every new
	 * session's agent in any of its projects gets first, before the
	 * project's own. For whoever may rename the organization
	 * (Organizations: Patch, an Organization Admin or Owner); /me only decides
	 * what to show: the API decides, and a refusal is shown as it comes.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canRename(ctx.org.id));
</script>

{#if allowed}
	{#key org.id}
		<InstructionsEditor
			load={() => getOrganizationInstructions(undefined, org.id)}
			save={(body) => setOrganizationInstructions(undefined, org.id, body)}
			lede="Given to the agent of every new session in every project of {org.name}, in its system prompt, before the project's own instructions. A project can add to them but not remove or override them. A change applies from a session's next start or resume; a running agent keeps what it started with."
		/>
	{/key}
{:else}
	<p role="alert">Editing an organization's agent instructions needs an Organization Admin or Owner.</p>
{/if}
