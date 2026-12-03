<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		skillsRegistry,
		skillBundleHref,
		skillErrorText,
		isNameChanged,
		formatBytes,
		SKILL_MAX_BYTES,
		type Skill,
		type EffectiveSkill,
		type SkillScope
	} from '$lib/api/skills';
	import { ApiError } from '$lib/api';

	/**
	 * Skills at one tier (IMM-2880, epic IMM-2875): the install's, an
	 * organization's or a project's, in the structure of the MCP servers tab
	 * (ProjectMcpServers). A skill is an uploaded zip with a SKILL.md; its name and
	 * description come from that file, so there is no rename or describe control:
	 * to change either, replace the bundle. A replace whose SKILL.md names another
	 * skill is refused by the server unless rename=true, so it asks first.
	 *
	 * Every member sees the list (a project's ProjectSkills: Read). The controls
	 * (upload, replace, delete, and the per-project switch) show only with
	 * `canManage`; the API still decides, so a 403 is shown like any refusal.
	 *
	 * The project's list is its effective set: its own skills plus the ones it
	 * inherits from its organization and the install, each with its tier. A Project
	 * Manager can switch an inherited one off for this project (it is edited where
	 * it lives). A switched-off skill keeps its name: it does not uncover a skill of
	 * the same name at a wider tier (docs/skills.md, Inheritance).
	 */
	let {
		projectID = '',
		scope = undefined,
		canManage = false
	}: {
		projectID?: string;
		// Which tier to edit; omitted, the project's own and what it inherits.
		scope?: SkillScope;
		canManage?: boolean;
	} = $props();

	const sc: SkillScope = $derived(scope ?? { tier: 'project', id: projectID });
	const tier = $derived(sc.tier);
	const reg = $derived(skillsRegistry(sc));

	const TIER_LABEL: Record<string, string> = { organization: 'Organization', install: 'Install' };
	const MANAGED_AT: Record<string, string> = { organization: 'the organization’s Skills tab', install: 'Settings' };

	// Both shapes the list can hold: the project's effective set, or a tier's own skills.
	type Row = Skill | EffectiveSkill;
	let skills: Row[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);

	// The one open question: delete, or a replace that would rename the skill.
	let confirm: { kind: 'delete'; skill: Row } | { kind: 'rename'; skill: Row; file: File } | null = $state(null);

	let uploadFile: File | null = $state(null);
	let uploadError: string | null = $state(null);
	let uploadInput: HTMLInputElement | undefined = $state();

	async function load() {
		loading = true;
		listError = null;
		try {
			skills = tier === 'project' ? await reg.effective() : await reg.list();
		} catch (e) {
			skills = [];
			listError =
				e instanceof ApiError && e.status === 403
					? `You do not have permission to see ${tier === 'project' ? 'this project’s' : tier === 'organization' ? 'this organization’s' : 'the installation’s'} skills.`
					: 'Could not load the skills. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	const isInherited = (s: Row) => tier === 'project' && s.tier !== 'project';
	const isOff = (s: Row) => 'switched_off' in s && s.switched_off;

	function clearMessages() {
		actionError = null;
		notice = null;
	}

	function tooBig(file: File): string | null {
		return file.size > SKILL_MAX_BYTES ? skillErrorText(new ApiError(413), tier) : null;
	}

	function pickUpload(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		uploadFile = input.files?.[0] ?? null;
		uploadError = null;
	}

	async function upload(event: SubmitEvent) {
		event.preventDefault();
		clearMessages();
		uploadError = null;
		if (!uploadFile) {
			uploadError = 'Choose the zip of the skill’s folder.';
			return;
		}
		const big = tooBig(uploadFile);
		if (big) {
			uploadError = big;
			return;
		}
		busy = true;
		try {
			const made = await reg.upload(uploadFile);
			uploadFile = null;
			if (uploadInput) uploadInput.value = '';
			notice = `${made.name} added.`;
			await load();
		} catch (e) {
			uploadError = skillErrorText(e, tier, 'add');
		} finally {
			busy = false;
		}
	}

	// A replace: the file is chosen on the row; the server says if it would rename.
	async function replace(skill: Row, file: File, rename: boolean) {
		clearMessages();
		const big = tooBig(file);
		if (big) {
			actionError = big;
			return;
		}
		busy = true;
		try {
			const next = await reg.replace(skill.id, file, rename);
			confirm = null;
			notice = rename && next.name !== skill.name ? `${skill.name} was replaced and is now ${next.name}.` : `${next.name} replaced.`;
			await load();
		} catch (e) {
			if (!rename && isNameChanged(e)) {
				confirm = { kind: 'rename', skill, file };
			} else {
				confirm = null;
				actionError = skillErrorText(e, tier, 'change');
				if (e instanceof ApiError && e.status === 404) await load();
			}
		} finally {
			busy = false;
		}
	}

	function pickReplace(skill: Row, event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (file) void replace(skill, file, false);
	}

	async function remove(skill: Row) {
		busy = true;
		clearMessages();
		try {
			await reg.remove(skill.id);
			confirm = null;
			notice = `${skill.name} deleted.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = skillErrorText(e, tier, 'delete');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	async function useInProject(skill: Row, use: boolean) {
		busy = true;
		clearMessages();
		try {
			const next = await reg.setUse(skill.id, use);
			skills = skills.map((s) => (s.id === next.id ? next : s));
		} catch (e) {
			actionError = skillErrorText(e, tier, 'change');
			// The checkbox moved before the answer; the list says what is stored.
			await load();
		} finally {
			busy = false;
		}
	}
</script>

<section class="skills" aria-labelledby="skills-heading">
	<h2 id="skills-heading">Skills</h2>
	{#if tier === 'project'}
		<p class="lede">
			A skill is a folder with a SKILL.md that gives this project’s agents instructions and files for one kind of task. A session
			gets the skills the project has when it starts. Skills marked Organization or Install are inherited: they are managed in
			{MANAGED_AT.organization} and {MANAGED_AT.install}, and here you can only turn one off for this project. A skill of the same
			name in this project takes the place of an inherited one.
		</p>
	{:else if tier === 'organization'}
		<p class="lede">
			Skills added here are inherited by every project of this organization. A project’s own skill of the same name takes its
			place in that project.
		</p>
	{:else}
		<p class="lede">
			Skills added here are inherited by every project of every organization on this installation. An organization’s or a
			project’s own skill of the same name takes its place there.
		</p>
	{/if}

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading skills…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if skills.length === 0}
		<p class="empty">No skills yet.</p>
	{:else}
		<ul class="list" aria-label="Skills">
			{#each skills as s (s.id)}
				{@const inherited = isInherited(s)}
				{@const off = isOff(s)}
				<li class="row" class:dim={off} data-tier={s.tier}>
					<div class="row-head">
						<code class="name">{s.name}</code>
						{#if inherited}
							<span class="chip chip-tier" data-tier={s.tier}>{TIER_LABEL[s.tier] ?? s.tier}</span>
						{/if}
						{#if off}<span class="chip chip-off">Off in this project</span>{/if}
					</div>
					{#if s.description}<p class="description">{s.description}</p>{/if}
					<p class="meta">{s.file_count} {s.file_count === 1 ? 'file' : 'files'} · {formatBytes(s.size_bytes)}</p>
					{#if inherited}
						<p class="meta">Inherited from the {s.tier}. Manage it in {MANAGED_AT[s.tier] ?? 'its own tier'}.</p>
					{/if}
					<div class="row-actions">
						{#if inherited && off}
							<p class="meta">Switch it on to download it.</p>
						{/if}
						{#if !off}
							<a class="button" href={skillBundleHref(sc, s.id, { inherited })} download>
								Download<span class="sr-only"> {s.name}</span>
							</a>
						{/if}
						{#if inherited}
							{#if canManage}
								<label class="check">
									<input
										type="checkbox"
										checked={!off}
										disabled={busy}
										onchange={(e) => useInProject(s, e.currentTarget.checked)}
									/>
									<span>Use in this project<span class="sr-only"> {s.name}</span></span>
								</label>
							{/if}
						{:else if canManage}
							<label class="button file-button" class:disabled={busy}>
								Replace<span class="sr-only"> {s.name}</span>
								<input
									class="sr-only"
									type="file"
									accept=".zip,application/zip"
									disabled={busy}
									aria-label="Replace the bundle of {s.name}"
									onchange={(e) => pickReplace(s, e)}
								/>
							</label>
							<button type="button" class="button danger" disabled={busy} onclick={() => ((confirm = { kind: 'delete', skill: s }), clearMessages())}>
								Delete<span class="sr-only"> {s.name}</span>
							</button>
						{/if}
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirm}
		<!-- A fixed dialog over the page, so it is on screen wherever the button that opened it sits (IMM-2803). -->
		{#if confirm.kind === 'delete'}
			<ConfirmDialog
				title="Delete {confirm.skill.name}?"
				confirmLabel="Delete"
				busyLabel="Deleting…"
				{busy}
				oncancel={() => (confirm = null)}
				onconfirm={() => confirm && confirm.kind === 'delete' && remove(confirm.skill)}
			>
				<p>The skill and its files are removed. A running session keeps the skills it started with.</p>
			</ConfirmDialog>
		{:else}
			<ConfirmDialog
				title="Rename {confirm.skill.name}?"
				confirmLabel="Replace and rename"
				busyLabel="Replacing…"
				danger={false}
				{busy}
				oncancel={() => (confirm = null)}
				onconfirm={() => confirm && confirm.kind === 'rename' && replace(confirm.skill, confirm.file, true)}
			>
				<p>
					The SKILL.md in {confirm.file.name} names a different skill than {confirm.skill.name}. Replacing the bundle will
					rename the skill to the name in that file. Use the name you meant, because anything that refers to the old name
					will no longer find it.
				</p>
			</ConfirmDialog>
		{/if}
	{/if}

	{#if canManage}
		<form class="set" onsubmit={upload} aria-label="Add a skill" novalidate>
			<h3>Add a skill</h3>
			<div class="field">
				<label for="skill-zip">Skill zip</label>
				<input
					id="skill-zip"
					bind:this={uploadInput}
					type="file"
					accept=".zip,application/zip"
					onchange={pickUpload}
					disabled={busy}
					aria-describedby={uploadError ? 'skill-zip-note skill-zip-error' : 'skill-zip-note'}
					aria-invalid={uploadError ? 'true' : undefined}
				/>
				<p class="field-note" id="skill-zip-note">
					A zip of the skill’s folder, with a SKILL.md at its top, at most {SKILL_MAX_BYTES / (1024 * 1024)} MiB. The skill’s
					name and description come from the SKILL.md, so to change either, replace the bundle.
				</p>
				{#if uploadError}<p class="field-error" id="skill-zip-error" role="alert">{uploadError}</p>{/if}
			</div>
			<div class="form-actions">
				<button type="submit" class="button primary" disabled={busy}>{busy ? 'Uploading…' : 'Add skill'}</button>
			</div>
		</form>
	{/if}
</section>

<style>
	.skills {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error,
	.field-error {
		margin: 0;
		color: var(--tone-red);
	}

	.field-error {
		font-size: 0.85rem;
	}

	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
	}

	.row.dim .name {
		opacity: 0.7;
	}

	.row-head {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.row-actions,
	.form-actions {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}

	.name {
		overflow-wrap: anywhere;
	}

	.description {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.chip {
		display: inline-flex;
		align-items: center;
		padding: 0.1rem 0.5rem;
		border: 1px solid currentColor;
		border-radius: 999px;
		font-size: 0.85rem;
		white-space: nowrap;
	}

	.chip-tier {
		background: var(--surface-2, transparent);
		border: 1px solid var(--border, currentColor);
	}

	.chip-off {
		color: var(--ink-dim);
	}

	.meta,
	.field-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.set {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.set h3 {
		margin: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field input[type='file'] {
		font: inherit;
		min-height: 44px;
		max-width: 30rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field input[aria-invalid='true'] {
		outline: 2px solid var(--tone-red);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.skills :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	/* The file input inside Replace is visually hidden; the label is the 44px target. */
	.file-button {
		position: relative;
		cursor: pointer;
	}

	.file-button.disabled {
		opacity: 0.6;
		cursor: default;
	}

	.file-button input:focus-visible + :global(*),
	.file-button:focus-within {
		outline: 2px solid var(--focus, currentColor);
		outline-offset: 2px;
	}

	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	@media (forced-colors: active) {
		.field input[aria-invalid='true'] {
			outline: 2px solid Highlight;
		}
	}
</style>
