<script lang="ts">
	import { untrack } from 'svelte';
	import type { Project } from '$lib/api';
	import { SessionController } from '$lib/components/sessions/sessionController.svelte';
	import NewSession from '$lib/components/sessions/NewSession.svelte';
	import { isOwnPersonal } from '$lib/orgLabel';
	import NoModelSetup from '$lib/components/NoModelSetup.svelte';

	/**
	 * The New session form (IMM-2594), shared by the dialog and the Sessions page's inline view, so there is one copy.
	 * The Project picker and the message are visible; the provider, model, image, title and options are in a
	 * collapsed Advanced options section (NewSession `advanced`). There is no Organization picker: the organization
	 * is the one selected in the main menu (IMM-2599), and the projects offered are that organization's. With none
	 * selected (several organizations and none chosen yet), every project the caller may start in is offered, each
	 * named with its organization. The rest of the form is the project page's own New session form, over a
	 * controller for the chosen project, so its validation, defaults and errors are not copied.
	 */
	let {
		active = true,
		projects,
		organization = null,
		meID,
		preselect = '',
		defaultProject = '',
		onpreselected,
		onstarted
	}: {
		/** Whether the form is live: false destroys the controller and reads nothing (a closed dialog). */
		active?: boolean;
		/** The projects the caller may start a session in. */
		projects: readonly Project[];
		/** The organization selected in the main menu, or null. */
		organization?: { id: string; name: string; personal?: boolean; created_by?: string } | null;
		/** The signed-in user, who owns the unsent first message kept per project (IMM-2596). */
		meID?: string;
		/** A project to start at, from the link that asked for this form (IMM-2795); used once, then `onpreselected` is called. */
		preselect?: string;
		/** The project to start at when none is preselected: the last session's (IMM-2795). Falls back to the first. */
		defaultProject?: string;
		/** The preselected project was applied: the caller drops it from the URL, so it is not applied again. */
		onpreselected?: () => void;
		/** A session was created. */
		onstarted: (id: string, project: Project) => void;
	} = $props();

	const offered = $derived(organization ? projects.filter((p) => p.organization_id === organization.id) : projects);
	let projectID = $state('');
	const chosen = $derived(offered.find((p) => p.id === projectID));
	const label = (p: Project) => (organization ? p.name : `${p.organization_slug} / ${p.name}`);

	// A list that moved under the choice falls back to the preselected project (once), the last session's, or the first.
	let consumed = false;
	$effect(() => {
		if (!active) return;
		if (!consumed && preselect !== '' && offered.some((p) => p.id === preselect)) {
			consumed = true;
			projectID = preselect;
			untrack(() => onpreselected?.());
			return;
		}
		if (!offered.some((p) => p.id === projectID)) {
			projectID = (offered.find((p) => p.id === defaultProject) ?? offered[0])?.id ?? '';
		}
	});

	// One controller per chosen project while active; becoming inactive, or choosing another, destroys it.
	let ctrl: SessionController | null = $state(null);
	$effect(() => {
		const p = active ? chosen : undefined;
		if (!p) {
			ctrl = null;
			return;
		}
		const c = new SessionController(p.id, p.organization_slug, meID);
		c.nav = { opened: (id) => onstarted(id, p), list: () => {} };
		void c.load();
		ctrl = c;
		return () => {
			c.destroy();
			ctrl = null;
		};
	});
</script>

<svelte:window onpagehide={() => ctrl?.flushDrafts()} />

{#if offered.length === 0}
	<p class="dim" role="status">You do not have a project where you can start a session{organization ? ` in ${organization.name}` : ''}.</p>
{:else}
	<div class="form" data-testid="new-session-form">
		<label class="field">
			<span>Project</span>
			<select value={projectID} onchange={(e) => (projectID = e.currentTarget.value)} aria-label="Project">
				{#each offered as p (p.id)}
					<option value={p.id}>{label(p)}</option>
				{/each}
			</select>
		</label>
		{#if ctrl}
			{#key chosen?.id}
				{#if ctrl.loading}
					<p role="status">Loading…</p>
				{:else if ctrl.listError}
					<p class="error" role="alert">{ctrl.listError}</p>
				{:else if ctrl.providers.length === 0 && organization && isOwnPersonal(organization, meID ?? null)}
					<!-- First run with no model (IMM-2737): the project's providers list is empty, which is what it is when no tier has a
					     provider with a default. Only the caller's OWN personal organization, where they are the Owner and may add one. -->
					<NoModelSetup organizationID={organization.id} onadded={() => void ctrl?.load()} />
				{:else}
					<NewSession {ctrl} advanced />
				{/if}
			{/key}
		{/if}
	</div>
{/if}

<style>
	.form {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.field {
		display: grid;
		gap: 0.25rem;
		font-size: 0.9rem;
		min-width: 0;
	}

	.field > span {
		font-weight: 600;
	}

	select {
		font: inherit;
		padding: 0.4rem 0.5rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		width: 100%;
		min-height: var(--touch, 44px);
	}

	.dim {
		color: var(--ink-dim);
	}

	.error {
		color: var(--red);
	}
</style>
