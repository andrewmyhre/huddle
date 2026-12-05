<script lang="ts">
	import GoalPanel from './GoalPanel.svelte';
	import StatusRow from './StatusRow.svelte';
	import type { ComponentProps } from 'svelte';

	/** Test harness (IMM-3068): a StatusRow whose goal snippet is a GoalPanel, as SessionThread passes it. */
	let { api, canManage }: { api: ComponentProps<typeof GoalPanel>['api']; canManage?: boolean } = $props();
	const ctrl = { imageOf: () => undefined, stopping: false, subscriptions: [], setPermissionMode: async () => {} } as never;
	const s = {
		id: 's1',
		view: null,
		messages: [],
		events: [],
		session: { status: 'running', provider_name: 'p', model: 'm', image_id: '', title: 'T', permission_mode: 'ask' }
	} as never;
</script>

<StatusRow {ctrl} {s}>
	{#snippet goal()}
		<GoalPanel projectID="p1" sessionID="s1" {api} {canManage} />
	{/snippet}
</StatusRow>
