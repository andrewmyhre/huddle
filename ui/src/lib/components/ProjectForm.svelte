<script lang="ts">
	import { type Organization, type Project, type Provider, type CreateProjectInput, type PatchProjectInput } from '$lib/api';
	import { ProjectFormModel, type ProvidersStatus } from './projectFormModel.svelte';
	import ProjectGeneralFields from './ProjectGeneralFields.svelte';
	import ProjectProvidersFields from './ProjectProvidersFields.svelte';
	import { panelId, tabId } from './settingsTabs';

	/**
	 * A form for one project. In `add` mode it builds a CreateProjectInput; in
	 * `edit` mode a PatchProjectInput. It never calls the API itself: on submit
	 * it hands the shaped payload to `onSubmit`, which the page uses to create
	 * or patch.
	 *
	 * The slug is fixed once created, so `edit` shows it but never sends it,
	 * and hides the input.
	 *
	 * allowed_providers is null (every provider) or a list (only those; an
	 * empty list none). For each chosen provider, models is omitted (every
	 * model that provider allows) or a list of ids.
	 *
	 * The API refuses a create or patch that sends allowed_providers at all,
	 * even null, unless the caller also has Providers: Read. So the key is sent
	 * only when it says something: on edit only once the user has changed the
	 * providers or models, on create only when the choice is not the default
	 * (every provider). When the providers cannot be chosen (`providersStatus`
	 * is `forbidden` or `failed`) the section is read-only and the key is never
	 * sent.
	 *
	 * Models: a provider with its own allowed_models offers exactly those. A
	 * provider that allows every model offers what `loadModels` returns for
	 * it, and falls back to typing an id when that fails or is not given.
	 *
	 * On the edit page (IMM-2459) the form is shown as two tab panels, General
	 * and Providers (`tab` names the visible one). Both stay mounted and share
	 * one model and one Save, so switching tabs never loses a typed value, and
	 * the payload is exactly what the one-page form sent. `onDirtyChange`
	 * reports whether there is an unsaved change.
	 */
	let {
		mode,
		existing,
		providers = [],
		providersStatus = 'ready',
		loadModels,
		onSubmit,
		busy = false,
		organizations = [],
		onOrganizationChange,
		preselectedOrganization,
		tab,
		idBase = 'ps',
		onDirtyChange
	}: {
		mode: 'add' | 'edit';
		existing?: Project;
		// The providers the project may choose from, its organization's; the page
		// fetches these with listOrganizationProviders. This form never calls the API itself.
		providers?: Provider[];
		// Where that fetch stands. `forbidden`: the caller lacks Providers:
		// Read. `failed`: the fetch failed. Both make the section read-only.
		providersStatus?: ProvidersStatus;
		// The models a provider's upstream lists (the page passes
		// listOrganizationProviderModels), for providers that allow every model.
		loadModels?: (providerID: string) => Promise<string[]>;
		onSubmit: (payload: CreateProjectInput | PatchProjectInput) => void;
		busy?: boolean;
		// The organizations a new project may go in (IMM-2185): those the
		// caller may create a project in. With more than one, add mode shows a
		// choice; with one it is shown and sent; with none no organization is
		// sent (the API's default). Edit mode shows the project's own, fixed.
		organizations?: Organization[];
		// Called with the organization chosen in add mode, so the page can offer
		// that organization's providers (IMM-2243): a project uses only its
		// own organization's. The choice made so far is dropped on a change.
		onOrganizationChange?: (organizationID: string) => void;
		// Add mode: the organization the form starts on, when it is one of
		// `organizations` (IMM-2558). Read when the form is built.
		preselectedOrganization?: string;
		// Edit page only: which pane is visible ('general' or 'providers'), or
		// another tab's key to hide the form. Absent: both panes, no tabs (add).
		tab?: string;
		idBase?: string;
		onDirtyChange?: (dirty: boolean) => void;
	} = $props();

	// The form is mounted fresh for each add/edit session. `existing` is
	// present only in edit mode and supplies the initial values.
	const model = new ProjectFormModel({
		mode: () => mode,
		existing: () => existing,
		providers: () => providers,
		providersStatus: () => providersStatus,
		loadModels: () => loadModels,
		organizations: () => organizations,
		busy: () => busy,
		onOrganizationChange: () => onOrganizationChange,
		preselected: () => preselectedOrganization
	});

	const submitLabel = $derived(existing ? 'Save' : 'Add project');
	const tabbed = $derived(tab !== undefined);
	const showSave = $derived(!tabbed || tab === 'general' || tab === 'providers');

	$effect(() => {
		model.syncUpstream();
	});

	$effect(() => {
		onDirtyChange?.(model.dirty);
	});

	function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		onSubmit(model.payload());
	}
</script>

<form class="project-form" onsubmit={submit}>
	{#if tabbed}
		<div class="panel" role="tabpanel" id={panelId(idBase, 'general')} aria-labelledby={tabId(idBase, 'general')} hidden={tab !== 'general'}>
			<ProjectGeneralFields {model} />
		</div>
		<div class="panel" role="tabpanel" id={panelId(idBase, 'providers')} aria-labelledby={tabId(idBase, 'providers')} hidden={tab !== 'providers'}>
			<ProjectProvidersFields {model} />
		</div>
	{:else}
		<ProjectGeneralFields {model} />
		<ProjectProvidersFields {model} />
	{/if}

	{#if busy}
		<p class="form-busy" role="status">Saving…</p>
	{/if}

	{#if showSave}
		<button type="submit" class="button primary" disabled={busy}>{submitLabel}</button>
	{/if}
</form>

<style>
.project-form {
		display: flex;
		flex-direction: column;
		gap: 20px;
		max-width: 52rem;
		margin: 0;
		/* Lets a select with a long option shrink to the screen. */
		min-width: 0;
	}

.button {
		font: inherit;
		padding: 8px 14px;
		border-radius: var(--radius-xs);
		border: var(--edge-control) solid var(--border);
		background: var(--surface);
		color: inherit;
		cursor: pointer;
	}

.button:hover {
		background: var(--border);
	}

.button.primary {
		background: var(--accent);
		border-color: var(--accent);
		color: var(--text-on-accent);
		align-self: flex-start;
	}

.button.primary:hover {
		background: var(--accent-hover);
	}

.form-busy {
		margin: 0;
		color: var(--ink-dim);
	}

	.panel {
		display: flex;
		flex-direction: column;
		gap: 20px;
		min-width: 0;
	}

	.panel[hidden] {
		display: none;
	}
</style>
