<script lang="ts">
	import type { ComponentProps } from 'svelte';
	import type { LabEvent } from '$lib/api';
	import GoalPanel from './GoalPanel.svelte';

	/** Test harness: a GoalPanel over events a test appends, so the panel's props change in place. */
	let { api, push = [] }: { api: ComponentProps<typeof GoalPanel>['api']; push?: string[] } = $props();
	let events: LabEvent[] = $state([]);
	let n = 0;
</script>

{#each push as code (code)}
	<button
		type="button"
		onclick={() => events.push({ seq: ++n, kind: 'notice', received_at: '', event: { notice: { code, text: 'x' } } })}>push {code}</button>
{/each}
<GoalPanel projectID="p1" sessionID="s1" {api} {events} />
