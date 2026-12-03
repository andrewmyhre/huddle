<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listProjectTokens,
		createProjectToken,
		revokeProjectToken,
		listOrganizationTokens,
		createOrganizationToken,
		revokeOrganizationToken,
		listInstallTokens,
		createInstallToken,
		revokeInstallToken,
		rotateProjectToken,
		rotateOrganizationToken,
		rotateInstallToken,
		problemText,
		ApiError,
		PROJECT_TOKEN_ROLES,
		PROJECT_TOKEN_GRID,
		tokenPermissionKey,
		ORGANIZATION_TOKEN_PROJECTS_GROUP,
		ORGANIZATION_TOKEN_DEFAULT_DAYS,
		INSTALL_TOKEN_PERMISSIONS,
		INSTALL_TOKEN_DEFAULT_DAYS,
		INSTALL_TOKEN_MAX_DAYS,
		type ProjectTokenPermission,
		type ProjectToken,
		type OrganizationToken,
		type InstallToken,
		type CreateProjectTokenInput,
		type CreateOrganizationTokenInput,
		type CreateInstallTokenInput
	} from '$lib/api';
	import { dayFromNow, expiryInstant, installExpiryProblem } from './tokenExpiry';

	/**
	 * The Tokens section of a project's settings (IMM-2150): create a token,
	 * see its secret once, list the project's tokens and revoke one. Shown only
	 * to a caller who may change the project; the API is still the authority
	 * (Projects: Patch in the project), so a 403 is handled like any error.
	 *
	 * The same component serves the organization's Tokens tab and the Admin's
	 * (IMM-2843, epic IMM-2836), chosen by `scope`:
	 *
	 * - project: the presets and the project grid; expiry optional, no default.
	 * - organization: the same presets and grid, in every project of the
	 *   organization; a custom set may also hold Projects: Read and Create
	 *   (never a preset: decision 3); expiry optional, 90 days by default.
	 * - install: no presets, a custom set of the six operator reads only;
	 *   expiry required, at most 365 days, 90 by default.
	 *
	 * `rowActions` is the seam for a per-token action beside Revoke (the Rotate
	 * button of IMM-2842, TokenRotateAction): a snippet given the token and the
	 * row API, rendered for live tokens. Nothing is rendered when it is not
	 * given. The row API's `rotate` opens the confirm that lives here, and its
	 * answer's secret goes through the same one-time reveal as a create.
	 *
	 * The secret lives only in `revealed` until the user dismisses it: it is
	 * never written to the list, storage or the URL, and the API never sends
	 * it again.
	 */
	// slug is shown so the caller can see the value to put in a path: every
	// project route takes the slug or the id (IMM-2179).
	let {
		scope = 'project',
		projectID = '',
		slug = '',
		organizationID = '',
		active = true,
		rowActions
	}: {
		scope?: 'project' | 'organization' | 'install';
		projectID?: string;
		slug?: string;
		organizationID?: string;
		/**
		 * False while a parent hides this section without unmounting it (the
		 * project settings' hidden tab panels): a revealed secret is dropped
		 * then, so it is not still on the page, one tab switch away, for the
		 * next person to look over the user's shoulder.
		 */
		active?: boolean;
		rowActions?: Snippet<[ProjectToken | OrganizationToken | InstallToken, RowActionsApi]>;
	} = $props();

	type AnyToken = ProjectToken | OrganizationToken | InstallToken;
	/** What the row-actions snippet may do: ask to rotate a token, and whether a request is in flight. */
	type RowActionsApi = { rotate: (t: AnyToken) => void; busy: boolean };
	type Role = AnyToken['role'];

	// The scope is fixed for the life of the component (a page mounts one per scope), so it is read once.
	// svelte-ignore state_referenced_locally
	const isInstall = scope === 'install';
	// svelte-ignore state_referenced_locally
	const isOrg = scope === 'organization';
	// What the token's reach is called in the page's own words.
	const reach = isInstall ? 'the installation' : isOrg ? 'this organization' : 'this project';
	const defaultDays = isInstall ? INSTALL_TOKEN_DEFAULT_DAYS : isOrg ? ORGANIZATION_TOKEN_DEFAULT_DAYS : null;
	const maxDays = isInstall ? INSTALL_TOKEN_MAX_DAYS : null;

	// The migration's CHECK on the name, for the browser's own validation (a
	// pattern attribute is anchored at both ends).
	const NAME_PATTERN = String.raw`[a-z0-9]([a-z0-9._\-]{0,62}[a-z0-9])?`;

	let tokens: AnyToken[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);

	let name = $state('');
	// The permissions the grid has ticked (IMM-2468). The presets fill it; a
	// set that equals a preset is sent as that role, any other as itself.
	let chosen = $state<string[]>(isInstall ? [] : [...PROJECT_TOKEN_ROLES[0].permissions]);
	// A date (YYYY-MM-DD). Empty is a token that never expires, which only a
	// project or organization token may be; the default is 90 days out for the
	// two scopes that have one.
	let expires = $state(defaultDays === null ? '' : dayFromNow(defaultDays));
	// Organization tokens: the Projects group is offered only on a custom set
	// (the Custom button, or any set that is not a preset).
	let customMode = $state(false);

	// The token just created and its secret, shown once.
	let revealed: { name: string; secret: string; replaces?: string } | null = $state(null);
	let copied = $state(false);
	$effect(() => {
		if (!active) {
			revealed = null;
			copied = false;
		}
	});
	let toRevoke: AnyToken | null = $state(null);
	let toRotate: AnyToken | null = $state(null);

	const sameSet = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x) => b.includes(x));
	// The preset the grid currently equals, if any.
	const activePreset = $derived(isInstall ? undefined : PROJECT_TOKEN_ROLES.find((r) => sameSet(r.permissions, chosen)));
	// The Projects group is a custom-only offer: an organization token shows it
	// once the set is custom, never beside an active preset.
	const showProjects = $derived(isOrg && (customMode || !activePreset));
	const groups = $derived(
		isInstall ? [] : showProjects ? [...PROJECT_TOKEN_GRID, ORGANIZATION_TOKEN_PROJECTS_GROUP] : PROJECT_TOKEN_GRID
	);
	// The newest day an install token may be given, for the date input.
	const maxDay = $derived(maxDays === null ? undefined : dayFromNow(maxDays));
	const expiryProblem = $derived(isInstall ? installExpiryProblem(expires, INSTALL_TOKEN_MAX_DAYS) : null);

	function fill(permissions: readonly string[]) {
		customMode = false;
		chosen = [...permissions];
	}

	function toggle(key: string, on: boolean) {
		chosen = on ? [...chosen.filter((k) => k !== key), key] : chosen.filter((k) => k !== key);
	}

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 409) return `${isInstall ? 'The installation' : isOrg ? 'This organization' : 'This project'} already has a token with that name (revoked tokens included). Choose another.`;
			const text = problemText(e.problem);
			if (e.status === 403) return text !== '' ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		loading = true;
		listError = null;
		try {
			tokens = isInstall
				? await listInstallTokens()
				: isOrg
					? await listOrganizationTokens(undefined, organizationID)
					: await listProjectTokens(undefined, projectID);
		} catch (e) {
			tokens = [];
			listError =
				e instanceof ApiError && e.status === 403
					? `You do not have permission to manage ${reach === 'the installation' ? 'the installation’s' : reach === 'this organization' ? 'this organization’s' : 'this project’s'} tokens.`
					: 'Could not load tokens. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	// The end of the chosen day, in the browser's time zone (held inside the bound for an install token).
	function expiryISO(day: string): string {
		return expiryInstant(day, maxDays).toISOString();
	}

	async function create(e: SubmitEvent) {
		e.preventDefault();
		busy = true;
		actionError = null;
		try {
			let out: { token: { name: string }; secret: string };
			if (isInstall) {
				const input: CreateInstallTokenInput = {
					name: name.trim(),
					permissions: chosen as NonNullable<CreateInstallTokenInput['permissions']>,
					expires_at: expiryISO(expires)
				};
				out = await createInstallToken(undefined, input);
			} else {
				const input: CreateProjectTokenInput & CreateOrganizationTokenInput = { name: name.trim() };
				if (activePreset) input.role = activePreset.role;
				else input.permissions = [...chosen] as ProjectTokenPermission[];
				if (expires !== '') input.expires_at = expiryISO(expires);
				out = isOrg ? await createOrganizationToken(undefined, organizationID, input) : await createProjectToken(undefined, projectID, input);
			}
			revealed = { name: out.token.name, secret: out.secret };
			copied = false;
			name = '';
			fill(isInstall ? [] : PROJECT_TOKEN_ROLES[0].permissions);
			expires = defaultDays === null ? '' : dayFromNow(defaultDays);
			await load();
		} catch (err) {
			actionError = describe(err);
		} finally {
			busy = false;
		}
	}

	async function copy() {
		if (!revealed) return;
		try {
			await navigator.clipboard.writeText(revealed.secret);
			copied = true;
		} catch {
			actionError = 'Could not copy. Select the secret and copy it by hand.';
		}
	}

	async function confirmRevoke() {
		const target = toRevoke;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			if (isInstall) await revokeInstallToken(undefined, target.id);
			else if (isOrg) await revokeOrganizationToken(undefined, organizationID, target.id);
			else await revokeProjectToken(undefined, projectID, target.id);
			toRevoke = null;
			await load();
		} catch (err) {
			actionError = describe(err);
			toRevoke = null;
		} finally {
			busy = false;
		}
	}

	// Rotating mints a replacement and starts the old token's 24 hour grace
	// (IMM-2842). The secret is shown once, as after a create; the list is
	// reloaded so the old token reads as rotated and expiring.
	async function confirmRotate() {
		const target = toRotate;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			const out = isInstall
				? await rotateInstallToken(undefined, target.id)
				: isOrg
					? await rotateOrganizationToken(undefined, organizationID, target.id)
					: await rotateProjectToken(undefined, projectID, target.id);
			revealed = { name: out.token.name, secret: out.secret, replaces: target.name };
			copied = false;
			toRotate = null;
			await load();
		} catch (err) {
			actionError = describeRotate(err);
			toRotate = null;
			// A 409 means the list on screen is stale (the token was rotated or
			// revoked elsewhere), so show the truth rather than a Rotate button
			// that will answer 409 again.
			if (err instanceof ApiError && err.status === 409) await load();
		} finally {
			busy = false;
		}
	}

	function describeRotate(e: unknown): string {
		if (e instanceof ApiError && e.status === 409) {
			// Two different 409s: no free replacement name (the server says so
			// in its detail), and a token that was already rotated or revoked.
			if (/rotated too many times/.test(problemText(e.problem))) {
				return 'This token has been rotated too many times to pick a free name for another replacement. Revoke its old replacements, then rotate again.';
			}
			return 'That token was already rotated or revoked. The list has been reloaded; rotate its replacement instead.';
		}
		return describe(e);
	}

	function when(s: string | null): string {
		return s === null ? '' : new Date(s).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
	}

	const STATUS_LABEL: Record<AnyToken['status'], string> = { active: 'Active', expired: 'Expired', revoked: 'Revoked' };
	const helpOf = (r: Role) => PROJECT_TOKEN_ROLES.find((x) => x.role === r)?.help ?? (r === 'Custom' ? 'Exactly the permissions listed.' : '');
</script>

<section class="tokens" aria-labelledby="tokens-heading">
	<h2 id="tokens-heading">Tokens</h2>
	{#if isInstall}
		<p class="lede" data-testid="scope-lede">
			An install token lets a service without a Google sign-in read the installation’s operator data: organizations,
			activity counts, users, providers, MCP servers and images. It never reaches any session or file. It must expire.
			Send it as <code>Authorization: Bearer &lt;secret&gt;</code>.
		</p>
	{:else if isOrg}
		<p class="lede" data-testid="scope-lede">
			An organization token lets a service without a Google sign-in, such as a backend, start and read the sessions of
			every project in this organization. Send it as <code>Authorization: Bearer &lt;secret&gt;</code>.
		</p>
	{:else}
		<p class="lede">
			A token lets a service without a Google sign-in, such as a backend, start and read this project’s
			sessions. Send it as <code>Authorization: Bearer &lt;secret&gt;</code>.
		</p>
	{/if}
	{#if !isInstall && !isOrg}
	<p class="lede project-ref">
		Name this project in a request path by its id, <code data-testid="project-id">{projectID}</code>: for
		example <code>/api/v1/projects/{projectID}/sessions</code>. Its slug,
		<code data-testid="project-slug">{slug}</code>, works too, within this project’s organization: a
		token’s slugs are resolved in its own project’s organization. A service should keep the id.
	</p>
	{/if}

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}

	{#if revealed}
		<div class="reveal" role="region" aria-label="New token secret">
			<p class="reveal-head">
				{#if revealed.replaces}
					Token “{revealed.name}” replaces “{revealed.replaces}”. Copy its secret now. You will not see it again.
				{:else}
					Token “{revealed.name}” created. Copy its secret now. You will not see it again.
				{/if}
			</p>
			{#if revealed.replaces}
				<p class="note" data-testid="rotate-grace">“{revealed.replaces}” keeps working for 24 hours (or until it would have expired, if sooner), so switch your service over now.</p>
			{/if}
			<div class="secret-row">
				<input
					class="secret"
					type="text"
					readonly
					aria-label="Secret"
					value={revealed.secret}
					onfocus={(e) => (e.currentTarget as HTMLInputElement).select()}
				/>
				<button type="button" class="button primary" onclick={copy}>{copied ? 'Copied' : 'Copy'}</button>
			</div>
			<p class="note">Huddle stores only a hash of it. If it is lost, revoke the token and create a new one.</p>
			<button type="button" class="button" onclick={() => (revealed = null)}>Done</button>
		</div>
	{/if}

	<form class="create" onsubmit={create} aria-label="Create a token">
		<div class="field">
			<label for="token-name">Token name</label>
			<input
				id="token-name"
				type="text"
				bind:value={name}
				required
				maxlength="64"
				pattern={NAME_PATTERN}
				autocomplete="off"
				spellcheck="false"
			/>
			<p class="field-note">Lowercase letters, digits, “.”, “_” and “-”. What the token starts is recorded as {isInstall ? 'token:install:' : isOrg ? 'token:org:' : 'token:'}&lt;name&gt;.</p>
		</div>
		<fieldset class="field">
			<legend>Permissions</legend>
			<p class="field-note">
				{#if isInstall}
					Tick the operator reads this token may make. You can give a token only what you hold. Nothing else can be given
					to an install token.
				{:else}
					Start from a preset, then tick or untick. You can give a token only what you hold in {isOrg ? 'this organization' : 'this project'}. Secrets,
					egress, tokens and role bindings can never be given to a token.
					{#if isOrg}Only a custom token can create projects.{/if}
				{/if}
			</p>
			{#if !isInstall}
			<div class="presets" role="group" aria-label="Presets">
				{#each PROJECT_TOKEN_ROLES as r (r.role)}
					<button
						type="button"
						class="button preset"
						class:primary={activePreset?.role === r.role}
						aria-pressed={activePreset?.role === r.role}
						title={r.help}
						onclick={() => fill(r.permissions)}
					>
						{r.role}{r.role === PROJECT_TOKEN_ROLES[0].role ? ' (default)' : ''}
					</button>
				{/each}
				{#if isOrg}
					<button
						type="button"
						class="button preset"
						class:primary={showProjects}
						aria-pressed={showProjects}
						onclick={() => (customMode = true)}
					>
						Custom
					</button>
				{/if}
				<button type="button" class="button preset" onclick={() => { fill([]); customMode = isOrg; }}>Clear</button>
			</div>
			{/if}
			<p class="field-note preset-help" data-testid="preset-help">
				{activePreset ? `${activePreset.role}: ${activePreset.help}` : chosen.length === 0 ? 'Nothing ticked: tick at least one permission.' : 'A custom set: the token holds exactly what is ticked.'}
			</p>
			{#if isInstall}
				<fieldset class="group">
					<legend>Operator reads</legend>
					<div class="verbs">
						{#each INSTALL_TOKEN_PERMISSIONS as p (p.key)}
							<label class="check">
								<input
									type="checkbox"
									checked={chosen.includes(p.key)}
									onchange={(e) => toggle(p.key, (e.currentTarget as HTMLInputElement).checked)}
								/>
								<span>{p.label}</span>
							</label>
						{/each}
					</div>
				</fieldset>
			{/if}
			{#each groups as g (g.resource)}
				<fieldset class="group">
					<legend>{g.label}</legend>
					<div class="verbs">
						{#each g.verbs as v (v.verb)}
							{@const key = tokenPermissionKey(g.resource, v.verb)}
							<label class="check">
								<input
									type="checkbox"
									checked={chosen.includes(key)}
									onchange={(e) => toggle(key, (e.currentTarget as HTMLInputElement).checked)}
								/>
								<span>{v.label}</span>
							</label>
						{/each}
					</div>
				</fieldset>
			{/each}
		</fieldset>
		<div class="field">
			<label for="token-expires">{isInstall ? 'Expires on' : 'Expires on (optional)'}</label>
			<input id="token-expires" type="date" bind:value={expires} required={isInstall} max={maxDay} />
			{#if isInstall}
				<p class="field-note">
					Required: an install token lasts at most {INSTALL_TOKEN_MAX_DAYS} days ({INSTALL_TOKEN_DEFAULT_DAYS} by default). It stops
					working at the end of that day.
				</p>
				{#if expiryProblem}<p class="error" role="alert" data-testid="expiry-problem">{expiryProblem}</p>{/if}
			{:else if isOrg}
				<p class="field-note">
					Set to {ORGANIZATION_TOKEN_DEFAULT_DAYS} days from today. Clear it for a token that never expires. It stops working at
					the end of that day.
				</p>
			{:else}
				<p class="field-note">Leave empty for a token that never expires. It stops working at the end of that day.</p>
			{/if}
		</div>
		<div>
			<button type="submit" class="button primary" disabled={busy || name.trim() === '' || chosen.length === 0 || expiryProblem !== null}>
				{busy ? 'Working…' : 'Create token'}
			</button>
		</div>
	</form>

	{#if loading}
		<p role="status">Loading tokens…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if tokens.length === 0}
		<p class="empty">No tokens yet.</p>
	{:else}
		<ul class="list" aria-label="Tokens">
			{#each tokens as t (t.id)}
				<li class="token">
					<div class="token-main">
						<span class="token-name">{t.name}</span>
						<span class="status status-{t.status}">{STATUS_LABEL[t.status]}</span>
						<span class="token-meta" title={helpOf(t.role)}>{t.role}</span>
						{#if t.permissions.length > 0}
							<span class="token-meta token-perms">Holds: {t.permissions.join(', ')}</span>
						{/if}
						<span class="token-meta">
							Created {when(t.created_at)}
							· {t.last_used_at ? `last used ${when(t.last_used_at)}` : 'never used'}
							· {t.expires_at ? `expires ${when(t.expires_at)}` : 'never expires'}
							{#if t.revoked_at}· revoked {when(t.revoked_at)}{/if}
						</span>
					</div>
					{#if t.status !== 'revoked'}
						<div class="row-actions">
							{@render rowActions?.(t, { rotate: (x) => (toRotate = x), busy })}
							<button type="button" class="button danger" onclick={() => (toRevoke = t)} disabled={busy}>Revoke</button>
						</div>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if toRotate}
		<ConfirmDialog
			title="Rotate “{toRotate.name}”?"
			confirmLabel="Rotate"
			busyLabel="Rotating…"
			danger={false}
			{busy}
			oncancel={() => (toRotate = null)}
			onconfirm={confirmRotate}
		>
			<p>
				A new token with the same access is created and its secret shown once. “{toRotate.name}” keeps working for 24
				hours (or until it would have expired, if sooner), then stops. A token can be rotated once.
			</p>
		</ConfirmDialog>
	{/if}

	{#if toRevoke}
		<ConfirmDialog
			title="Revoke “{toRevoke.name}”?"
			confirmLabel="Revoke"
			busyLabel="Revoking…"
			{busy}
			oncancel={() => (toRevoke = null)}
			onconfirm={confirmRevoke}
		>
			<p>Anything using it is refused from now on. This cannot be undone, and the name stays taken.</p>
		</ConfirmDialog>
	{/if}
</section>

<style>
	.tokens {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}

	h2 {
		margin: 0;
	}

	.lede,
	.empty,
	.note,
	.field-note {
		margin: 0;
		color: var(--ink-dim);
	}

	.field-note,
	.note {
		font-size: var(--text-s);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	code {
		font-family: var(--font-mono, monospace);
		overflow-wrap: anywhere;
	}

	.create {
		display: grid;
		gap: var(--space-m);
	}

	.field {
		display: grid;
		gap: var(--space-xs);
		margin: 0;
		padding: 0;
		border: none;
		min-width: 0;
	}

	.field label,
	.field legend {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field input[type='text'],
	.field input[type='date'],
	.secret {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		/* A 44px touch target on a phone (IMM-2843). */
		min-height: 44px;
		box-sizing: border-box;
	}

	.presets {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.preset {
		min-height: 44px;
	}

	.group {
		display: grid;
		gap: var(--space-xs);
		margin: 0;
		padding: var(--space-s);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		min-width: 0;
	}

	.group legend {
		padding: 0 var(--space-xs);
	}

	/* Each tick is a 44px-high target, two to a row on a phone. */
	.verbs {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(9rem, 1fr));
		gap: var(--space-xxs);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s);
		min-height: 44px;
		font-weight: var(--font-medium);
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.row-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.token-perms {
		overflow-wrap: anywhere;
	}

	.reveal {
		display: grid;
		gap: var(--space-s);
		padding: var(--space-m);
		border: 1px solid var(--tone-amber);
		border-radius: var(--radius-m);
		background: var(--surface);
		justify-items: start;
	}

	.reveal-head {
		margin: 0;
		font-weight: var(--font-semibold);
		color: var(--tone-amber);
	}

	.secret-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
		width: 100%;
	}

	.secret {
		flex: 1 1 16rem;
		font-family: var(--font-mono, monospace);
		max-width: none;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
	}

	.token {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s) var(--space-m);
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
	}

	.token-main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs) var(--space-s);
		min-width: 0;
	}

	.token-name {
		font-weight: var(--font-semibold);
		font-family: var(--font-mono, monospace);
		overflow-wrap: anywhere;
	}

	.token-meta {
		flex-basis: 100%;
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.status {
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
	}

	.status-active {
		color: var(--tone-green);
	}

	.status-expired {
		color: var(--tone-amber);
	}

	.status-revoked {
		color: var(--tone-gray);
	}
</style>
