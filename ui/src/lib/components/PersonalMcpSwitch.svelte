<script lang="ts">
	import { onMount } from 'svelte';
	import { problemText, ApiError } from '$lib/api';
	import {
		getOrgPersonalMcp,
		setOrgPersonalMcp,
		getProjectPersonalMcp,
		setProjectPersonalMcp
	} from '$lib/api/personalMcpSwitch';

	/**
	 * The allow_personal_mcp switch of an organization or a project (IMM-2749).
	 * A personal MCP server is a person's own account, so an agent that reads
	 * project files could carry them out through it. Personal servers attach
	 * only when the organization and the project both allow it, and the
	 * default is off in a team organization and on in a personal one. For
	 * whoever may patch the organization or the project; the API decides, and
	 * a refusal is shown as it comes. A change applies from a session's next
	 * start or resume.
	 */
	let { scope, id }: { scope: 'organization' | 'project'; id: string } = $props();

	let allow = $state(false);
	let isDefault = $state(true);
	let orgAllows = $state(true);
	let status: 'loading' | 'ready' | 'failed' = $state('loading');
	let saving = $state(false);
	let message = $state('');
	let failure = $state('');

	const noun = $derived(scope === 'organization' ? 'organization' : 'project');

	function apply(d: { allow_personal_mcp: boolean; explicit: boolean; organization_allows_personal_mcp?: boolean }) {
		allow = d.allow_personal_mcp;
		isDefault = !d.explicit;
		orgAllows = d.organization_allows_personal_mcp ?? true;
	}

	onMount(async () => {
		try {
			apply(scope === 'organization' ? await getOrgPersonalMcp(undefined, id) : await getProjectPersonalMcp(undefined, id));
			status = 'ready';
		} catch (e) {
			failure = (e instanceof ApiError && problemText(e.problem)) || 'The switch could not be read.';
			status = 'failed';
		}
	});

	async function toggle(e: Event) {
		const next = (e.currentTarget as HTMLInputElement).checked;
		saving = true;
		message = '';
		failure = '';
		try {
			apply(scope === 'organization' ? await setOrgPersonalMcp(undefined, id, next) : await setProjectPersonalMcp(undefined, id, next));
			message = 'Saved. It applies from each session’s next start or resume.';
		} catch (err) {
			allow = !next;
			failure = (err instanceof ApiError && problemText(err.problem)) || 'The switch could not be saved.';
		} finally {
			saving = false;
		}
	}
</script>

<section aria-labelledby="personal-mcp-{scope}">
	<h3 id="personal-mcp-{scope}">Personal MCP servers</h3>
	<p class="lede">
		A personal MCP server is someone&rsquo;s own account, such as their Gmail. An agent that can read this {noun}&rsquo;s files
		could send them out through it, so personal servers attach to a session only when the organization and the project both
		allow it. It is off by default in a team organization and its projects, and on in a personal one.
	</p>
	{#if status === 'loading'}
		<p role="status">Loading&hellip;</p>
	{:else if status === 'failed'}
		<p role="alert">{failure}</p>
	{:else}
		<label class="row">
			<input type="checkbox" bind:checked={allow} disabled={saving} onchange={toggle} />
			<span>Allow personal MCP servers in this {noun}{isDefault ? ' (default)' : ''}</span>
		</label>
		{#if scope === 'project' && allow && !orgAllows}
			<p data-testid="personal-mcp-org-off">The organization has this off, so personal servers still do not attach here.</p>
		{/if}
		{#if message}<p role="status">{message}</p>{/if}
		{#if failure}<p role="alert">{failure}</p>{/if}
	{/if}
</section>

<style>
	.row {
		display: flex;
		gap: var(--space-s);
		align-items: center;
		min-height: 44px;
	}

	.lede {
		color: var(--ink-dim);
	}
</style>
