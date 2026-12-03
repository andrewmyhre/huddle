<script lang="ts">
	import { getMcpTools, setMcpTools, type McpToolsView } from '$lib/api/mcpServers';
	import { problemText, ApiError } from '$lib/api';

	/**
	 * Which of one MCP server's tools the project's sessions load (IMM-2870).
	 * All tools is the default; a list stores exactly those names, so a tool the
	 * server adds later stays out until it is ticked. The tools come from the
	 * server itself, so they are fetched when the panel is opened, never with the
	 * server list (listing dials the remote server). Everyone may look; the
	 * controls need `canManage` (ProjectMCPServers: Patch) and the API still decides.
	 */
	let {
		projectID,
		serverID,
		serverName,
		canManage = false
	}: { projectID: string; serverID: string; serverName: string; canManage?: boolean } = $props();

	let open = $state(false);
	let loading = $state(false);
	let saving = $state(false);
	let error = $state<string | null>(null);
	// The stored choice, and the server's own list read when the panel opened.
	let saved = $state<{ all: boolean; selected: string[] } | null>(null);
	let catalog = $state<{ name: string; description?: string }[]>([]);
	let catalogError = $state<string | undefined>(undefined);
	// The draft: every tool, or the ticked names.
	let all = $state(true);
	let ticked = $state<string[]>([]);

	// A saved name the server no longer lists stays on screen, so the stale choice can be seen and removed.
	const missing = $derived(ticked.filter((n) => !catalog.some((t) => t.name === n)));
	const dirty = $derived(
		saved !== null && (all !== saved.all || (!all && (ticked.length !== saved.selected.length || ticked.some((n) => !saved?.selected.includes(n)))))
	);
	const canSave = $derived(canManage && !saving && dirty && (all || ticked.length > 0));
	const summary = $derived(saved === null ? '' : saved.all ? 'All tools' : `${saved.selected.length} selected`);

	function adopt(v: { all: boolean; selected: string[] }) {
		saved = { all: v.all, selected: [...v.selected] };
		all = v.all;
		ticked = [...v.selected];
	}

	function describe(e: unknown, what: string): string {
		return e instanceof ApiError ? problemText(e.problem) || `Could not ${what} (${e.status}).` : `Could not ${what}.`;
	}

	async function toggle() {
		open = !open;
		if (!open || saved || loading) return;
		loading = true;
		error = null;
		try {
			const v = await getMcpTools(undefined, projectID, serverID);
			catalog = v.tools ?? [];
			catalogError = v.tools_error;
			adopt(v);
		} catch (e) {
			error = describe(e, 'read the tools');
		} finally {
			loading = false;
		}
	}

	function tick(name: string, on: boolean) {
		ticked = on ? [...ticked, name] : ticked.filter((n) => n !== name);
	}

	async function save() {
		saving = true;
		error = null;
		try {
			// The answer to a PUT has no tools: the list that is showing stays.
			adopt(await setMcpTools(undefined, projectID, serverID, all ? null : ticked));
		} catch (e) {
			error = describe(e, 'save');
		} finally {
			saving = false;
		}
	}
</script>

<div class="tools">
	<button type="button" class="button" aria-expanded={open} onclick={toggle}>
		Tools<span class="sr-only"> of {serverName}</span>{summary ? ` (${summary})` : ''}
	</button>
	{#if open}
		<div class="panel" role="group" aria-label="Tools of {serverName}">
			{#if loading}<p class="meta" role="status">Reading the server's tools…</p>{/if}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
			{#if saved}
				<label class="check">
					<input type="checkbox" checked={all} disabled={!canManage || saving} onchange={(e) => (all = e.currentTarget.checked)} />
					<span>All tools<span class="sr-only"> of {serverName}</span></span>
				</label>
				<p class="meta">
					{#if all}Sessions load every tool, including ones the server adds later.{:else}Sessions load only the ticked tools. A tool the server adds later is not loaded until you tick it.{/if}
				</p>
				{#if catalogError}<p class="meta" role="status">Could not list the server's tools: {catalogError}.</p>{/if}
				{#if !all}
					<ul class="names" aria-label="Tools">
						{#each catalog as t (t.name)}
							<li>
								<label class="check">
									<input
										type="checkbox"
										checked={ticked.includes(t.name)}
										disabled={!canManage || saving}
										onchange={(e) => tick(t.name, e.currentTarget.checked)}
									/>
									<span><code>{t.name}</code>{#if t.description}<span class="meta"> {t.description}</span>{/if}</span>
								</label>
							</li>
						{/each}
						{#each missing as n (n)}
							<li>
								<label class="check">
									<input type="checkbox" checked disabled={!canManage || saving} onchange={(e) => tick(n, e.currentTarget.checked)} />
									<span><code>{n}</code><span class="meta"> The server does not list this tool now.</span></span>
								</label>
							</li>
						{/each}
					</ul>
					{#if ticked.length === 0}<p class="meta">Tick at least one tool, or choose All tools.</p>{/if}
				{/if}
				{#if canManage}
					<div class="row-actions">
						<button type="button" class="button primary" onclick={save} disabled={!canSave}>{saving ? 'Saving…' : 'Save tools'}</button>
					</div>
				{/if}
			{/if}
		</div>
	{/if}
</div>

<style>
	.tools {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.panel {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: 1px solid var(--border, currentColor);
		border-radius: var(--radius-xs);
	}
	.names {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 0;
		max-height: 18rem;
		overflow-y: auto;
		min-width: 0;
	}
	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}
	.error {
		margin: 0;
		color: var(--tone-red);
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
	.row-actions {
		display: flex;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}
	.tools :global(.button) {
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
</style>
