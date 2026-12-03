<script lang="ts">
	import AppShell from '$lib/components/AppShell.svelte';
	import Page from '../../routes/+page.svelte';

	// The app's layout in a test: the shell around the home page, which registers the sessions list in the left pane
	// itself (IMM-2939).
</script>

<AppShell>
	<Page />
</AppShell>
