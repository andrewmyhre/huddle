<script lang="ts">
	import GoalPanel from './GoalPanel.svelte';
	import StatusRow from './StatusRow.svelte';
	import type { ComponentProps } from 'svelte';
	import type { LabEvent } from '$lib/api';

	/** Test harness (IMM-3068): a StatusRow whose goal snippet is a GoalPanel, as SessionThread passes it. */
	let { api, canManage, push = [] }: { api: ComponentProps<typeof GoalPanel>['api']; canManage?: boolean; push?: string[] } = $props();
	let events: LabEvent[] = $state([]);
	let n = 0;
	const ctrl = { imageOf: () => undefined, stopping: false, subscriptions: [], setPermissionMode: async () => {} } as never;
	const s = {
		id: 's1',
		view: null,
		messages: [],
		events: [],
		session: { status: 'running', provider_name: 'p', model: 'm', image_id: '', title: 'T', permission_mode: 'ask' }
	} as never;
</script>

{#each push as code (code)}
	<button type="button" onclick={() => events.push({ seq: ++n, kind: 'notice', received_at: '', event: { notice: { code, text: 'x' } } })}>push {code}</button>
{/each}
<div class="follow">
<StatusRow {ctrl} {s}>
	{#snippet goal()}
		<GoalPanel projectID="p1" sessionID="s1" {api} {canManage} {events} />
	{/snippet}
</StatusRow>
<textarea aria-label="Message"></textarea>
</div>
