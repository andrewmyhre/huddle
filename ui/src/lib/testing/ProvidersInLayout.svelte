<script lang="ts">
	// Test harness (IMM-2365): the Providers tab inside the real organization layout.
	import Layout from '../../routes/orgs/[org]/(tabs)/+layout.svelte';
	import Providers from '../../routes/orgs/[org]/(tabs)/providers/+page.svelte';
</script>

<Layout>
	{#snippet children()}
		<Providers />
	{/snippet}
</Layout>
