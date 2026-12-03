<script lang="ts">
	import type { Me, Organization } from '$lib/api';
	import LeftPane from './LeftPane.svelte';
	import SectionMenu from './SectionMenu.svelte';
	import { orgTabs, type OrgTabKey } from './orgTabs';
	import type { SectionMenuItem } from '$lib/sectionMenu';

	/**
	 * The Organizations section's menu in the left pane (IMM-2941): today's organization tabs as entries, with Back to
	 * Sessions. The organization's pages mount it from their layout; the project pages (/projects, /projects/<slug>),
	 * which belong to the section too, mount it for the selected organization with `current` set to their own entry.
	 */
	let { org, me, current }: { org: Pick<Organization, 'id' | 'slug' | 'name'>; me: Me | null; current: OrgTabKey | null } = $props();

	const items: SectionMenuItem[] = $derived(orgTabs(org, me).map((t) => ({ key: t.key, label: t.label, href: t.href, current: t.key === current })));
</script>

<LeftPane level="section" label="Organization"><SectionMenu title={org.name} label="Organization sections" {items} /></LeftPane>
