<script lang="ts">
	import { onMount } from 'svelte';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listProjectPermissionRules,
		deleteProjectPermissionRule,
		createProjectPermissionRule,
		listOrganizationPermissionRules,
		deleteOrganizationPermissionRule,
		createOrganizationPermissionRule,
		listInstallPermissionRules,
		deleteInstallPermissionRule,
		createInstallPermissionRule,
		setProjectPermissionRuleOff,
		problemText,
		ApiError,
		type ProjectPermissionRule
	} from '$lib/api';

	/**
	 * The Always allow rules of a project's settings (IMM-2417): the rules
	 * people stored from permission prompts, which let matching tool calls run
	 * without a prompt in every session of the project, with a delete for
	 * each. A rule can also be added here (IMM-2900), by tool and an optional pattern (empty: every call to the tool, IMM-2904), which the server checks as it
	 * does an Always allow on a prompt (so a personal MCP tool is refused) and gives to running sessions at once.
	 * Adding needs PermissionRules: Create (a Contributor). Deleting needs PermissionRules: Delete (a Project Manager); the API
	 * is the authority, so a 403 is shown like any error. The list is the project's
	 * effective one (IMM-2906): a rule from the organization or the install is
	 * labelled with its tier and has no Delete (it is removed at its own tier) but a
	 * "Use in this project" switch (IMM-2908: PUT and DELETE .../override, a Project
	 * Manager's; the API decides, so a 403 is shown), and one the project switched
	 * off is dimmed and labelled. A deleted rule stops applying in running sessions at once.
	 *
	 * IMM-2908: the same list and add form serve the organization's Permissions tab
	 * and the Admin page's, chosen by `scope` (as ProjectSkills does). A tier's own
	 * rules have no switch and no tier label, and the tier routes answer no
	 * delivery counts (IMM-2907 delivers the rules to sessions).
	 */
	type Scope = { tier: 'project'; id: string } | { tier: 'organization'; id: string } | { tier: 'install' };
	let { projectID = '', scope = undefined }: { projectID?: string; scope?: Scope } = $props();
	const sc: Scope = $derived(scope ?? { tier: 'project', id: projectID });
	const tier = $derived(sc.tier);
	const TIER_WORDS = { project: 'project', organization: 'organization', install: 'install' } as const;
	const THIS = { project: 'this project’s', organization: 'this organization’s', install: 'the install’s' } as const;
	const reg = $derived(
		sc.tier === 'project'
			? {
					list: () => listProjectPermissionRules(undefined, sc.id),
					create: async (t: string, p: string) => (await createProjectPermissionRule(undefined, sc.id, t, p)).undelivered,
					remove: async (id: string) => (await deleteProjectPermissionRule(undefined, sc.id, id)).stopped
				}
			: sc.tier === 'organization'
				? {
						list: () => listOrganizationPermissionRules(undefined, sc.id),
						create: async (t: string, p: string) => (await createOrganizationPermissionRule(undefined, sc.id, t, p), [] as string[]),
						remove: async (id: string) => (await deleteOrganizationPermissionRule(undefined, sc.id, id), [] as string[])
					}
				: {
						list: () => listInstallPermissionRules(),
						create: async (t: string, p: string) => (await createInstallPermissionRule(undefined, t, p), [] as string[]),
						remove: async (id: string) => (await deleteInstallPermissionRule(undefined, id), [] as string[])
					}
	);

	let rules: ProjectPermissionRule[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);
	let toDelete: ProjectPermissionRule | null = $state(null);
	let notice: string | null = $state(null);
	let toolName = $state('');
	let pattern = $state('');
	let adding = $state(false);
	let switching: string | null = $state(null);
	let addError: string | null = $state(null);

	// Who added each rule, by name (IMM-2202).
	$effect(() => userDirectory.want(rules.map((r) => r.created_by)));

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 403) return `You do not have permission to delete ${TIER_WORDS[tier]} rules.`;
			if (e.status === 404) return 'That rule is already gone.';
			const text = problemText(e.problem);
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		loading = true;
		listError = null;
		try {
			rules = await reg.list();
		} catch (e) {
			rules = [];
			listError =
				e instanceof ApiError && e.status === 403
					? `You do not have permission to see ${THIS[tier]} rules.`
					: 'Could not load the rules. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function add(e: SubmitEvent) {
		e.preventDefault();
		if (toolName.trim() === '' || adding) return;
		adding = true;
		addError = null;
		notice = null;
		try {
			const undelivered = await reg.create(toolName.trim(), pattern.trim());
			toolName = '';
			pattern = '';
			if (undelivered.length > 0)
				notice = `${undelivered.length} running session${undelivered.length === 1 ? ' has' : 's have'} not taken the rule yet. ${undelivered.length === 1 ? 'It keeps' : 'They keep'} asking until the session reconnects.`;
			await load();
		} catch (err) {
			addError =
				err instanceof ApiError && err.status === 403
					? `You do not have permission to add ${TIER_WORDS[tier]} rules.`
					: describe(err);
		} finally {
			adding = false;
		}
	}

	async function confirmDelete() {
		const target = toDelete;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			const stopped = await reg.remove(target.id);
			toDelete = null;
			notice =
				stopped.length > 0
					? `${stopped.length} running session${stopped.length === 1 ? ' was' : 's were'} stopped because the rule could not be taken away from ${stopped.length === 1 ? 'its' : 'their'} agent. Send ${stopped.length === 1 ? 'it' : 'each'} a message to resume with the current rules.`
					: null;
			await load();
		} catch (e) {
			actionError = describe(e);
			toDelete = null;
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	// Switch an inherited rule off for this project, or back on (IMM-2908). The row is replaced by the answer.
	async function useInProject(r: ProjectPermissionRule, use: boolean, box: HTMLInputElement) {
		if (sc.tier !== 'project') return;
		switching = r.id;
		actionError = null;
		notice = null;
		try {
			const updated = await setProjectPermissionRuleOff(undefined, sc.id, r.id, !use);
			rules = rules.map((x) => (x.id === r.id ? updated : x));
		} catch (e) {
			// checked is one-way from the row, which a failure leaves as it was: put the box back.
			box.checked = !use;
			actionError =
				e instanceof ApiError && e.status === 403 ? 'You do not have permission to switch project rules.' : describe(e);
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			switching = null;
		}
	}

	function when(s: string): string {
		return new Date(s).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
	}
</script>

<section class="rules" aria-labelledby="rules-heading">
	<h2 id="rules-heading">Always allow rules</h2>
	{#if tier === 'project'}
		<p class="lede">
			A rule lets matching tool calls run without asking, in every session of this project, until it is deleted
			here. Add one below or with Always allow on a permission prompt. Adding or deleting one takes effect in running
			sessions at once. A rule from the organization or the install is removed at its own tier; switch it off here
			to stop it applying to this project.
		</p>
	{:else}
		<p class="lede">
			A rule lets matching tool calls run without asking, in every session of every project of
			{tier === 'organization' ? 'this organization' : 'the install'}, until it is deleted here. A project’s
			Manager can switch it off for that project.
		</p>
	{/if}

	<form class="add" onsubmit={add}>
		<label>
			Tool
			<input type="text" bind:value={toolName} placeholder="WebFetch" autocomplete="off" spellcheck="false" required />
		</label>
		<label>
			Pattern (optional)
			<input type="text" bind:value={pattern} placeholder="domain:www.amazon.com.au" autocomplete="off" spellcheck="false" />
		</label>
		<button type="submit" class="button primary" disabled={adding || toolName.trim() === ''}>{adding ? 'Adding…' : 'Add rule'}</button>
	</form>
	<p class="hint" data-testid="whole-tool-note">
		Leave the pattern empty to allow every call to that tool, whatever its input: a Bash rule with no pattern runs any
		command, a Write rule any file write. Personal MCP tools and Huddle Mail always ask.
	</p>
	{#if addError}
		<p class="error" role="alert">{addError}</p>
	{/if}

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading rules…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if rules.length === 0}
		<p class="empty">No rules yet.</p>
	{:else}
		<ul class="list" aria-label="Always allow rules">
			{#each rules as r (r.id)}
				<li class="rule">
					<div class="rule-main" class:off={r.switched_off}>
						<code class="rule-text">{r.rule}</code>
						{#if tier === 'project' && r.tier !== 'project'}<span class="meta tier" data-testid="rule-tier">From {r.tier === 'organization' ? 'the organization' : 'the install'}</span>{/if}
						{#if r.switched_off}<span class="meta off-label" data-testid="rule-off">Switched off for this project</span>{/if}
						{#if r.rule_content === ''}<span class="meta every">every call</span>{/if}
						<span class="meta" title={userDirectory.title(r.created_by)}>Added by {userDirectory.label(r.created_by)}, {when(r.created_at)}</span>
					</div>
					{#if tier === 'project' && r.tier !== 'project'}
						<label class="check">
							<input type="checkbox" aria-label="Use {r.rule} in this project" checked={!r.switched_off} disabled={switching === r.id} onchange={(e) => useInProject(r, e.currentTarget.checked, e.currentTarget)} />
							<span aria-hidden="true">Use in this project</span>
						</label>
					{:else}
						<button type="button" class="button danger" onclick={() => (toDelete = r)} disabled={busy}>Delete</button>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if toDelete}
		<ConfirmDialog
			title="Delete “{toDelete.rule}”?"
			confirmLabel="Delete"
			busyLabel="Deleting…"
			{busy}
			oncancel={() => (toDelete = null)}
			onconfirm={confirmDelete}
		>
			<p>Matching calls are asked about again, in running sessions too.</p>
		</ConfirmDialog>
	{/if}
</section>

<style>
	.rules {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	.lede,
	.hint,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.hint {
		margin: 0;
		font-size: 0.9rem;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.notice {
		margin: 0;
		color: var(--tone-amber);
	}

	.add {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-s, 0.5rem);
	}

	.add label {
		display: grid;
		gap: 0.15rem;
		font-weight: var(--font-semibold);
	}

	.add input {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		min-width: 0;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}

	.rule {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
		min-width: 0;
	}

	.rule-main {
		display: grid;
		gap: 0.15rem;
		min-width: 0;
	}

	.rule-text {
		overflow-wrap: anywhere;
	}

	.off .rule-text {
		opacity: 0.55;
		text-decoration: line-through;
	}

	.off-label {
		font-weight: var(--font-semibold);
	}

	.check {
		display: inline-flex;
		align-items: center;
		gap: 0.4rem;
	}

	.meta {
		color: var(--ink-dim);
		font-size: 0.85rem;
	}
</style>
