<script lang="ts">
	import { ApiError, createOrganizationProvider, problemText, type CreateProviderInput, type PatchProviderInput } from '$lib/api';
	import ProviderForm from '$lib/components/ProviderForm.svelte';

	/**
	 * The first-run state with no model (IMM-2737, docs/personal-organization.md, question 6): neither the project, its
	 * organization nor the install has a default provider, so the New session form cannot start anything. The user
	 * reaches here only in their own personal organization, of which they are the Owner, so they may add their own
	 * provider right here: the same provider form as the organization's Providers page, creating it in that
	 * organization. `onadded` runs once it exists, for the form to read the project's choices again.
	 */
	let { organizationID, onadded }: { organizationID: string; onadded: () => void } = $props();

	let busy = $state(false);
	let error = $state<string | null>(null);

	async function submit(payload: CreateProviderInput | PatchProviderInput) {
		busy = true;
		error = null;
		try {
			await createOrganizationProvider(undefined, organizationID, payload as CreateProviderInput);
			onadded();
		} catch (e) {
			error = e instanceof ApiError ? problemText(e.problem) || `The server refused that (${e.status}).` : 'Something went wrong. Please try again.';
		} finally {
			busy = false;
		}
	}
</script>

<section class="no-model" aria-labelledby="no-model-title" data-testid="no-model">
	<h3 id="no-model-title">No model is set up</h3>
	<p>No model is set up: ask the Admin, or add your own provider.</p>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	<ProviderForm mode="add" {busy} onSubmit={submit} />
</section>

<style>
	.no-model {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.error {
		color: var(--red);
	}
</style>
