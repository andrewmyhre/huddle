<script lang="ts">
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import PersonalMcpSwitch from '$lib/components/PersonalMcpSwitch.svelte';
	import { organizationHref } from '$lib/routing';
	import { MCP_CALLBACK_PARAMS } from '$lib/mcpCallback';

	/** The Details tab (IMM-2365): the organization's basic details. */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	// The personal MCP switch is read with Organizations: Read and set with
	// Organizations: Patch, the permission that renames the organization.
	const canSwitch = $derived(organizationAccess(ctx.me).canRename(ctx.org.id));

	// An organization MCP server's sign-in ends at /orgs/<id>?tab=mcp&mcp_result=... (the
	// callback, server/mcprealm.go); the MCP servers tab is its own page, so carry the
	// outcome there (IMM-2745).
	$effect(() => {
		const q = page.url.searchParams;
		if (q.get('tab') !== 'mcp') return;
		const out = new URLSearchParams([...q.entries()].filter(([k]) => (MCP_CALLBACK_PARAMS as readonly string[]).includes(k)));
		const target = `${organizationHref(org)}/mcp-servers${out.size > 0 ? `?${out.toString()}` : ''}`;
		goto(target, { replaceState: true });
	});

	function when(iso: string): string {
		return new Date(iso).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
	}
</script>

<section aria-labelledby="org-details">
	<h2 id="org-details">Details</h2>
	<dl>
		<dt>Name</dt>
		<dd>{org.name}</dd>
		<dt>Slug</dt>
		<dd class="mono">{org.slug}</dd>
		<dt>Created</dt>
		<dd>{when(org.created_at)}</dd>
	</dl>
</section>

{#if canSwitch}
	{#key org.id}
		<PersonalMcpSwitch scope="organization" id={org.id} />
	{/key}
{/if}

<style>
	dl {
		display: grid;
		grid-template-columns: minmax(0, max-content) minmax(0, 1fr);
		gap: var(--space-xs) var(--space-m);
		margin: 0;
	}

	dt {
		color: var(--ink-dim);
	}

	dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
</style>
