<script lang="ts">
	import PersonalTokens from '$lib/components/PersonalTokens.svelte';

	/** Account > Tokens (IMM-2871, IMM-2941): the personal API tokens that act as the user. */
</script>

<div class="stack">
	<header>
		<h1>Account</h1>
	</header>
	<PersonalTokens />
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}
</style>
