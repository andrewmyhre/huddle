<script lang="ts">
	import ProjectTokens from '$lib/components/ProjectTokens.svelte';
	import TokenRotateAction from '$lib/components/TokenRotateAction.svelte';

	/** ProjectTokens with the Rotate action wired as the three pages wire it, for the component tests. */
	let {
		scope = 'project',
		projectID = '',
		organizationID = '',
		active = true
	}: { scope?: 'project' | 'organization' | 'install'; projectID?: string; organizationID?: string; active?: boolean } = $props();
</script>

<ProjectTokens {scope} {projectID} {organizationID} {active}>
	{#snippet rowActions(t, actions)}
		<TokenRotateAction token={t} rotate={actions.rotate} busy={actions.busy} />
	{/snippet}
</ProjectTokens>
