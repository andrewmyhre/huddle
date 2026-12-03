<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { problemText, ApiError } from '$lib/api';
	import {
		listMcpServers,
		createMcpServer,
		patchMcpServer,
		deleteMcpServer,
		connectMcpServer,
		disconnectMcpServer,
		setMcpClient,
		completeMcpOAuth,
		needsManualClient,
		connectErrorText,
		completeErrorText,
		type McpServer
	} from '$lib/api/personalMcp';
	import { isSecureAddress, keepPastedAddress } from '$lib/mcpSignIn';
	import { mcpCallbackText, type McpCallback } from '$lib/mcpCallback';
	import { mcpHost, mcpPersonalNameProblem, mcpUrlProblem, MCP_NAME_MAX, MCP_PERSONAL_PREFIX } from '$lib/mcpRules';

	/**
	 * The signed-in user's own MCP servers (IMM-2750, plan item 4h of the personal organization design): the Connections
	 * section of the account page. Each is the user's own account on that host: only they can see, connect or remove it
	 * (the routes are /api/v1/me/mcp-servers, keyed by the session's subject), and a session they start may use it under
	 * the launch rules of docs/mcp-servers.md. Servers of the organization, project or install tier are managed in their
	 * own realm's settings, not here. Nothing here shows or keeps a token: a client secret is typed into a password
	 * field, sent once and cleared.
	 */
	let {
		callback = null,
		onCallbackHandled,
		navigate = (url: string) => window.location.assign(url)
	}: {
		// The sign-in outcome the callback put in the address (/account?mcp_result=...), shown once.
		callback?: McpCallback | null;
		onCallbackHandled?: () => void;
		// Where the browser is sent to sign in; replaceable for tests.
		navigate?: (url: string) => void;
	} = $props();

	const AUTH_LABEL: Record<string, string> = { oauth: 'OAuth', none: 'No sign-in' };
	// Text plus a shape, never colour alone.

const STATUS: Record<string, { icon: string; label: string }> = {
		connected: { icon: '✓', label: 'Connected' },
		needs_auth: { icon: '!', label: 'Needs sign-in' },
		error: { icon: '✕', label: 'Error' }
	};

	let servers: McpServer[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);

	// The one open question: connect (with the shared-account warning), disconnect or delete.
	let confirm: { kind: 'connect' | 'disconnect' | 'delete'; server: McpServer } | null = $state(null);
	// The manual client form, open for one server.
	let manual: McpServer | null = $state(null);
	// The connect dialog's choice; off each time it opens.
	let allowWrite = $state(false);
	// The connect dialog's redirect choice: sign in by pasting the address back (IMM-2708).
	let pasteBack = $state(false);
	// A paste-back sign-in in progress for one server: the sign-in page to open (null when only finishing one begun earlier).
	let pending: { server: McpServer; authorizeUrl: string | null } | null = $state(null);
	let pasted = $state('');
	let pasteError: string | null = $state(null);
	let clientID = $state('');
	let clientSecret = $state('');
	let clientError: string | null = $state(null);
	let clientTouched = $state(false);

	// The add form.
	let name = $state('');
	let url = $state('');
	let authKind = $state<'oauth' | 'none'>('oauth');
	let transport = $state<'http' | 'sse'>('http');
	let touched = $state({ name: false, url: false });
	let formError: string | null = $state(null);

	const nameProblem = $derived(touched.name || name !== '' ? mcpPersonalNameProblem(name) : null);
	const urlProblem = $derived(touched.url || url !== '' ? mcpUrlProblem(url.trim()) : null);
	const clientIDProblem = $derived(clientTouched && clientID.trim() === '' ? 'Enter the client id.' : null);

	function describe(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			if (e.status === 403) return `You cannot ${what} MCP servers here.`;
			if (e.status === 404) return 'That server is already gone.';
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
			servers = await listMcpServers();
		} catch (e) {
			servers = [];
			listError = 'Could not load your MCP servers. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	// The callback's message, once, then the page may drop it from the URL.
	let callbackNote: { ok: boolean; text: string } | null = $state(null);
	$effect(() => {
		const c = callback;
		if (!c) return;
		untrack(() => {
			callbackNote = { ok: c.result === 'connected', text: mcpCallbackText(c) };
			onCallbackHandled?.();
		});
	});

	function resetForm() {
		name = '';
		url = '';
		authKind = 'oauth';
		transport = 'http';
		touched = { name: false, url: false };
		formError = null;
	}

	async function add(event: SubmitEvent) {
		event.preventDefault();
		formError = null;
		actionError = null;
		notice = null;
		touched = { name: true, url: true };
		if (nameProblem || urlProblem) return;
		const input = {
			name,
			url: url.trim(),
			transport,
			auth_kind: authKind,
			oauth_callback: 'web' as const,
			enabled: true
		};
		busy = true;
		try {
			const made = await createMcpServer(undefined, input);
			resetForm();
			notice = made.auth_kind === 'oauth' ? `${made.name} added. Connect it to sign in.` : `${made.name} added.`;
			await load();
		} catch (e) {
			formError = describe(e, 'change');
		} finally {
			busy = false;
		}
	}

	function ask(kind: 'connect' | 'disconnect' | 'delete', server: McpServer) {
		actionError = null;
		notice = null;
		callbackNote = null;
		manual = null;
		allowWrite = false;
		pasteBack = server.oauth_callback === 'loopback';
		confirm = { kind, server };
	}

	async function connect(server: McpServer) {
		busy = true;
		actionError = null;
		// Set once the setting has been changed, which signs the server out whatever happens next.
		let settingChanged = false;
		try {
			// The redirect choice is the server's setting: change it first, which signs the server out.
			if (pasteBack !== (server.oauth_callback === 'loopback')) {
				const next = await patchMcpServer(undefined, server.id, { oauth_callback: pasteBack ? 'loopback' : 'web' });
				servers = servers.map((s) => (s.id === next.id ? next : s));
				server = next;
				settingChanged = true;
			}
			const { authorize_url } = await connectMcpServer(undefined, server.id, { allow_write: allowWrite });
			// Only ever send the browser to a secure address.
			if (!isSecureAddress(authorize_url)) {
				confirm = null;
				actionError = 'The server offered a sign-in address that is not a plain https address, so it was not opened.';
				return;
			}
			if (server.oauth_callback === 'loopback') {
				// The provider sends the browser to an address that cannot load: the person opens the page
				// themselves (a link they tap, which a phone allows) and pastes that address back.
				confirm = null;
				openPending(server, authorize_url);
				return;
			}
			navigate(authorize_url);
		} catch (e) {
			confirm = null;
			if (needsManualClient(e)) {
				openManual(server);
			} else {
				actionError = connectErrorText(e);
				if (settingChanged) {
					// Not reverted: the person chose it. But it signed the server out, so say so.
					actionError = `The sign-in method was changed and ${server.name} is now signed out, but the sign-in could not be started. ${actionError} Press Connect again.`;
					await load();
				} else if (e instanceof ApiError && e.status === 404) await load();
			}
		} finally {
			busy = false;
		}
	}

	function openPending(server: McpServer, authorizeUrl: string | null) {
		manual = null;
		pasted = '';
		pasteError = null;
		notice = null;
		pending = { server, authorizeUrl };
	}

	async function finishPasteBack(event: SubmitEvent) {
		event.preventDefault();
		const p = pending;
		if (!p) return;
		pasteError = null;
		if (pasted.trim() === '') {
			pasteError = 'Paste the address your browser showed after you signed in.';
			return;
		}
		busy = true;
		try {
			await completeMcpOAuth(undefined, p.server.id, pasted.trim());
		} catch (e) {
			pasteError = completeErrorText(e);
			// A plain 422 (a mistyped address, or no state in it) does not burn the sign-in, so the
			// value stays to be corrected. Any other answer has used or lost the single-use code: not kept.
			if (!keepPastedAddress(e)) pasted = '';
			// A sign-in that is gone cannot be finished here: say so where the form was, and let Connect start another.
			if (e instanceof ApiError && (e.status === 404 || e.status === 410)) {
				actionError = pasteError;
				pending = null;
			}
			busy = false;
			return;
		}
		pasted = '';
		pending = null;
		busy = false;
		notice = `${p.server.name} connected.`;
		await load();
	}

	function openManual(server: McpServer) {
		manual = server;
		clientID = '';
		clientSecret = '';
		clientError = null;
		clientTouched = false;
	}

	async function saveClient(event: SubmitEvent) {
		event.preventDefault();
		const server = manual;
		if (!server) return;
		clientTouched = true;
		clientError = null;
		if (clientID.trim() === '') return;
		busy = true;
		try {
			await setMcpClient(undefined, server.id, {
				client_id: clientID.trim(),
				...(clientSecret !== '' ? { client_secret: clientSecret } : {})
			});
		} catch (e) {
			clientError = describe(e, 'change');
			busy = false;
			return;
		}
		// The secret has been sent; it is not kept.
		clientSecret = '';
		manual = null;
		busy = false;
		await load();
		// The warning comes before every Connect, this one too.
		ask('connect', servers.find((s) => s.id === server.id) ?? server);
	}

	async function disconnect(server: McpServer) {
		busy = true;
		try {
			await disconnectMcpServer(undefined, server.id);
			confirm = null;
			notice = `${server.name} disconnected. Sessions started from now on cannot use it until it is connected again.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = describe(e, 'change');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	async function remove(server: McpServer) {
		busy = true;
		try {
			await deleteMcpServer(undefined, server.id);
			confirm = null;
			if (manual?.id === server.id) manual = null;
			notice = `${server.name} deleted. A running session keeps the servers it started with.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = describe(e, 'delete');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	async function toggle(server: McpServer, enabled: boolean) {
		busy = true;
		actionError = null;
		notice = null;
		try {
			const next = await patchMcpServer(undefined, server.id, { enabled });
			servers = servers.map((s) => (s.id === next.id ? next : s));
		} catch (e) {
			actionError = describe(e, 'change');
			await load();
		} finally {
			busy = false;
		}
	}

	// Brings a confirm into view and puts focus on its safe button.
	function reveal(node: HTMLElement) {
		node.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
		node.querySelector('button')?.focus();
	}
</script>

<section class="mcp" aria-labelledby="mcp-heading">
	<h2 id="mcp-heading">Connections</h2>
	<p class="lede">
		Your own accounts on remote MCP servers. Only you can see or use them, and a session you start can use them under the
		rules for personal servers (sessions with other people in them leave them out unless you keep them on). Servers
		of an organization, a project or this installation are managed in that organization’s, project’s or Settings.
	</p>

	{#if callbackNote}
		<p class={callbackNote.ok ? 'notice' : 'error'} role={callbackNote.ok ? 'status' : 'alert'}>
			<span aria-hidden="true">{callbackNote.ok ? '✓' : '✕'}</span>
			{callbackNote.text}
		</p>
	{/if}
	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading MCP servers…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if servers.length === 0}
		<p class="empty">You have no personal MCP servers yet.</p>
	{:else}
		<ul class="list" aria-label="Your MCP servers">
			{#each servers as s (s.id)}
				{@const st = STATUS[s.status] ?? { icon: '?', label: s.status }}
				<li class="row" class:dim={!s.enabled}>
					<div class="row-head">
						<code class="name">{s.name}</code>
						<span class="chip chip-{s.status}"><span aria-hidden="true">{st.icon}</span> {st.label}</span>
						{#if !s.enabled}<span class="chip chip-off">Disabled</span>{/if}
					</div>
					<p class="meta">{mcpHost(s.url)} · {AUTH_LABEL[s.auth_kind] ?? s.auth_kind}{s.client_secret_set ? ' · client secret set' : ''}{s.auth_kind === 'oauth' && s.oauth_callback === 'loopback' ? ' · paste-back sign-in' : ''}</p>
					{#if s.status_detail}<p class="meta">{s.status_detail}</p>{/if}
					<div class="row-actions">
						{#if s.auth_kind === 'oauth'}
							<button type="button" class="button" onclick={() => ask('connect', s)} disabled={busy}>
								{s.oauth_connected ? 'Reconnect' : 'Connect'}<span class="sr-only"> {s.name}</span>
							</button>
							{#if s.oauth_callback === 'loopback'}
								<button type="button" class="button" onclick={() => openPending(s, null)} disabled={busy}>
									Paste address<span class="sr-only"> for {s.name}</span>
								</button>
							{/if}
							{#if s.oauth_connected}
								<button type="button" class="button" onclick={() => ask('disconnect', s)} disabled={busy}>
									Disconnect<span class="sr-only"> {s.name}</span>
								</button>
							{/if}
						{/if}
						<label class="check">
							<input type="checkbox" checked={s.enabled} disabled={busy} onchange={(e) => toggle(s, e.currentTarget.checked)} />
							<span>Enabled<span class="sr-only"> {s.name}</span></span>
						</label>
						<button type="button" class="button danger" onclick={() => ask('delete', s)} disabled={busy}>
							Delete<span class="sr-only"> {s.name}</span>
						</button>
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirm}
		<!-- A fixed dialog over the page, so it is on screen wherever the button that opened it sits (IMM-2803). -->
		{#if confirm.kind === 'connect'}
			<ConfirmDialog
				title="{confirm.server.oauth_connected ? 'Reconnect' : 'Connect'} {confirm.server.name}?"
				confirmLabel="Connect"
				busyLabel="Connecting…"
				danger={false}
				{busy}
				oncancel={() => (confirm = null)}
				onconfirm={() => confirm && connect(confirm.server)}
			>
				<p class="warning" role="note">
					Sessions you start will act as you on {mcpHost(confirm.server.url)}. Nobody else can use this connection.
				</p>
				<label class="check">
					<input type="checkbox" bind:checked={allowWrite} disabled={busy} />
					<span>Allow changes (write access)</span>
				</label>
				<p class="meta">Off, the agent can only read. On, it may also change things on {mcpHost(confirm.server.url)}.</p>
				<label class="check">
					<input type="checkbox" bind:checked={pasteBack} disabled={busy} />
					<span>Sign in by pasting the address back</span>
				</label>
				<p class="meta">
					For a provider that refuses Huddle’s own callback address. You sign in, your browser shows a page that cannot be reached,
					and you paste that page’s address here. Changing this signs the server out.
				</p>
				{#if pasteBack}
					<p>You will open the sign-in page, then paste an address back here.</p>
				{:else}
					<p>You will be sent to the server to sign in, then brought back here.</p>
				{/if}
			</ConfirmDialog>
		{:else if confirm.kind === 'disconnect'}
			<ConfirmDialog
				title="Disconnect {confirm.server.name}?"
				confirmLabel="Disconnect"
				busyLabel="Disconnecting…"
				{busy}
				oncancel={() => (confirm = null)}
				onconfirm={() => confirm && disconnect(confirm.server)}
			>
				<p>The sign-in is revoked and forgotten. Sessions started from now on cannot use this server until it is connected again.</p>
			</ConfirmDialog>
		{:else}
			<ConfirmDialog
				title="Delete {confirm.server.name}?"
				confirmLabel="Delete"
				busyLabel="Deleting…"
				{busy}
				oncancel={() => (confirm = null)}
				onconfirm={() => confirm && remove(confirm.server)}
			>
				<p>The server and its sign-in are removed. A running session keeps the servers it started with.</p>
			</ConfirmDialog>
		{/if}
	{/if}

	{#if pending}
		<form class="set" onsubmit={finishPasteBack} aria-label="Finish signing in to {pending.server.name}" use:reveal>
			<h3>Finish signing in to <code>{pending.server.name}</code></h3>
			{#if pending.authorizeUrl}
				<p>
					<a class="button primary" href={pending.authorizeUrl} target="_blank" rel="noopener noreferrer">Open the sign-in page</a>
				</p>
			{:else}
				<p class="meta">Start with Connect if you have not signed in yet.</p>
			{/if}
			<p>
				After you sign in, your browser shows a page that can’t be reached. Copy that page’s address and paste it here.
			</p>
			<div class="field">
				<label for="mcp-paste">Address of the page that could not be reached</label>
				<input
					id="mcp-paste"
					type="text"
					inputmode="url"
					bind:value={pasted}
					autocomplete="off"
					autocapitalize="off"
					spellcheck="false"
					placeholder="http://127.0.0.1:33418/callback?code=…"
					aria-invalid={pasteError ? 'true' : undefined}
					aria-describedby={pasteError ? 'mcp-paste-error' : undefined}
				/>
				{#if pasteError}<p class="field-error" id="mcp-paste-error" role="alert">{pasteError}</p>{/if}
			</div>
			<div class="form-actions">
				<button type="submit" class="button primary" disabled={busy}>{busy ? 'Finishing…' : 'Finish'}</button>
				<button type="button" class="button" onclick={() => ((pending = null), (pasted = ''))} disabled={busy}>Cancel</button>
			</div>
		</form>
	{/if}

	{#if manual}
		<form class="set" onsubmit={saveClient} aria-label="OAuth client for {manual.name}">
			<h3>OAuth client for <code>{manual.name}</code></h3>
			<p class="meta">
				{mcpHost(manual.url)} does not register clients automatically. Create an OAuth client with it, with Huddle’s
				callback address as its redirect, and enter its id here. Saving a new client signs the server out: its old sign-in
				is dropped and you connect again.
			</p>
			<div class="field">
				<label for="mcp-client-id">Client id</label>
				<input
					id="mcp-client-id"
					type="text"
					bind:value={clientID}
					onblur={() => (clientTouched = true)}
					autocomplete="off"
					autocapitalize="off"
					spellcheck="false"
					aria-invalid={clientIDProblem ? 'true' : undefined}
					aria-describedby={clientIDProblem ? 'mcp-client-id-error' : undefined}
				/>
				{#if clientIDProblem}<p class="field-error" id="mcp-client-id-error">{clientIDProblem}</p>{/if}
			</div>
			<div class="field">
				<label for="mcp-client-secret">Client secret</label>
				<input
					id="mcp-client-secret"
					type="password"
					bind:value={clientSecret}
					autocomplete="off"
					aria-describedby="mcp-client-secret-note"
					placeholder={manual.client_secret_set ? 'set' : ''}
				/>
				<p class="field-note" id="mcp-client-secret-note">
					{manual.client_secret_set ? 'A secret is set. Leave this blank to keep it.' : 'Optional, for a client that has one.'}
					It is write-only: once saved it cannot be read back.
				</p>
			</div>
			{#if clientError}<p class="error" role="alert">{clientError}</p>{/if}
			<div class="form-actions">
				<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : 'Save and connect'}</button>
				<button type="button" class="button" onclick={() => (manual = null)} disabled={busy}>Cancel</button>
			</div>
		</form>
	{/if}

	<form
		class="set"
		onsubmit={add}
		aria-label="Add a personal MCP server"
		aria-describedby={formError ? 'mcp-form-error' : undefined}
		novalidate
	>
		<h3>Add a server</h3>
		<div class="field">
			<label for="mcp-url">Server address</label>
			<input
				id="mcp-url"
				type="text"
				inputmode="url"
				bind:value={url}
				onblur={() => (touched.url = true)}
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				placeholder="https://"
				aria-invalid={urlProblem ? 'true' : undefined}
				aria-describedby={urlProblem ? 'mcp-url-note mcp-url-error' : 'mcp-url-note'}
			/>
			<p class="field-note" id="mcp-url-note">https only, a public address, no user name, password or query string.</p>
			{#if urlProblem}<p class="field-error" id="mcp-url-error">{urlProblem}</p>{/if}
		</div>
		<div class="field">
			<label for="mcp-name">Server name</label>
			<input
				id="mcp-name"
				type="text"
				bind:value={name}
				onblur={() => (touched.name = true)}
				maxlength={MCP_NAME_MAX + 10}
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				aria-invalid={nameProblem ? 'true' : undefined}
				aria-describedby={nameProblem ? 'mcp-name-note mcp-name-error' : 'mcp-name-note'}
			/>
			<p class="field-note" id="mcp-name-note">
				Starts with {MCP_PERSONAL_PREFIX}, then lower-case letters, digits and single underscores, at most {MCP_NAME_MAX} characters in all. Its tools are named
				mcp__{MCP_PERSONAL_PREFIX}name__tool. It cannot be changed later.
			</p>
			{#if nameProblem}<p class="field-error" id="mcp-name-error">{nameProblem}</p>{/if}
		</div>
		<fieldset class="field">
			<legend>Sign-in</legend>
			<label class="check"><input type="radio" name="mcp-auth" value="oauth" bind:group={authKind} /> <span>OAuth</span></label>
			<label class="check"><input type="radio" name="mcp-auth" value="none" bind:group={authKind} /> <span>None</span></label>
		</fieldset>
		<div class="field">
			<label for="mcp-transport">Transport</label>
			<select id="mcp-transport" bind:value={transport}>
				<option value="http">Streamable HTTP</option>
				<option value="sse">SSE</option>
			</select>
		</div>
		{#if formError}<p class="error" id="mcp-form-error" role="alert">{formError}</p>{/if}
		<div class="form-actions">
			<button type="submit" class="button primary" disabled={busy}>{busy ? 'Adding…' : 'Add server'}</button>
		</div>
	</form>
</section>

<style>
	.mcp {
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

	.warning {
		margin: 0;
		padding: var(--space-s, 0.5rem) var(--space-m, 1rem);
		border-left: 3px solid var(--tone-amber);
		background: var(--surface);
		font-weight: var(--font-semibold);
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

	.chip {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		padding: 0.1rem 0.5rem;
		border: 1px solid currentColor;
		border-radius: 999px;
		font-size: 0.85rem;
		white-space: nowrap;
	}

	.chip-connected {
		color: var(--tone-green, inherit);
	}

	.chip-needs_auth {
		color: var(--tone-amber);
	}

	.chip-error {
		color: var(--tone-red);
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

	.field label,
	.field legend {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field input[type='text'],
	.field input[type='password'],
	.field select {
		font: inherit;
		min-height: 44px;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field input[aria-invalid='true'] {
		border-color: var(--tone-red);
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

	.mcp :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}


	/* Forced colours replace the tones and every border with system colours, so the
	   chips, rows and dialogs keep their outlines. The one thing a colour alone marked
	   is an invalid field, so it gets an outline the system draws too. */
	@media (forced-colors: active) {
		.field input[aria-invalid='true'] {
			outline: 2px solid Highlight;
		}
	}
</style>
