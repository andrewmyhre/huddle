<script lang="ts">
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import {
		listOrganizations,
		listProjects,
		getMe,
		problemText,
		ApiError,
		type Me,
		type Organization,
		type Project
	} from '$lib/api';
	import { isMultiOrg } from '$lib/routing';
	import BarTitle from '$lib/components/BarTitle.svelte';
	import { narrow } from '$lib/narrow.svelte';
	import Breadcrumb from '$lib/components/Breadcrumb.svelte';
	import OrgMenuPane from '$lib/components/OrgMenuPane.svelte';
	import { orgTabs, currentOrgTab } from '$lib/components/orgTabs';
	import { setOrgContext } from '$lib/components/orgContext';
	import '$lib/components/orgSection.css';

	/**
	 * One organization (IMM-2185), split into pages (IMM-2365): Details,
	 * Projects, Providers, Roles and Access, Invitations, each a page of its
	 * own under /orgs/{org}. Since IMM-2941 the pages are the Organizations
	 * section's menu in the left pane (OrgMenuPane), not a tab bar. This layout loads the organization, the caller
	 * and the projects once, shows the name, and hands the
	 * data to the page below through context.
	 */

	let { children }: { children: Snippet } = $props();

	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'missing' }
		| { kind: 'ready'; org: Organization; multiOrg: boolean };

	let view = $state<View>({ kind: 'loading' });
	let me: Me | null = $state(null);
	let projects: Project[] = $state([]);

	// Only read while a tab page is on screen, which is only when ready.
	setOrgContext({
		get org() {
			return (view as Extract<View, { kind: 'ready' }>).org;
		},
		get me() {
			return me;
		},
		get multiOrg() {
			return (view as Extract<View, { kind: 'ready' }>).multiOrg;
		},
		get projects() {
			return projects;
		}
	});

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 403) return text ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			return text || `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load(ref: string) {
		view = { kind: 'loading' };
		try {
			const [orgs, user] = await Promise.all([listOrganizations(), getMe().catch(() => null)]);
			me = user;
			const org = orgs.find((o) => o.slug === ref || o.id === ref);
			if (!org) {
				view = { kind: 'missing' };
				return;
			}
			projects = await listProjects(undefined, { organization: org.id });
			view = { kind: 'ready', org, multiOrg: isMultiOrg(user) };
		} catch (e) {
			view = { kind: 'error', message: describe(e) };
		}
	}

	$effect(() => {
		load(page.params.org ?? '');
	});

	/** On a phone the organization's name sits in the shell's bar (IMM-3066) and the page's h1 stays for screen readers only. */
	const phone = $derived(narrow.current);
	const tabs = $derived(view.kind === 'ready' ? orgTabs(view.org, me) : []);
	const current = $derived(currentOrgTab(page.url.pathname));
	const title = $derived(
		view.kind === 'ready' ? `${tabs.find((t) => t.key === current)?.label ?? 'Organization'} - ${view.org.name}` : 'Organization'
	);
</script>

<svelte:head><title>{title}</title></svelte:head>

{#if view.kind === 'loading'}
	<p role="status">Loading organization…</p>
{:else if view.kind === 'error'}
	<p class="error" role="alert">{view.message}</p>
{:else if view.kind === 'missing'}
	<div class="stack">
		<h1>Not found</h1>
		<p>There is no such organization, or you are not in it.</p>
		<p><a href="/orgs">Go to organizations</a></p>
	</div>
{:else}
	{@const org = view.org}
	{#if phone}
		<BarTitle>
			<span class="bar-name" data-testid="bar-name">{view.kind === 'ready' ? view.org.name : ''}</span>
		</BarTitle>
	{/if}
	<div class="stack org-section">
		<header>
			<Breadcrumb items={[{ label: 'Organizations', href: '/orgs' }, { label: org.name }]} />
			<h1 class:visually-hidden={phone}>{org.name}</h1>
			<p class="lede">{org.slug}</p>
		</header>

		<OrgMenuPane {org} {me} {current} />

		{@render children()}
	</div>
{/if}

<style>
	.stack {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-xl);
		min-width: 0;
	}

	.error {
		color: var(--red);
	}

	.bar-name {
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: var(--font-semibold);
	}
</style>
