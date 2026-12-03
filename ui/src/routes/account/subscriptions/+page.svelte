<script lang="ts">
	import PersonalSubscriptions from '$lib/components/PersonalSubscriptions.svelte';
	import SubscriptionDefaultSetting from '$lib/components/SubscriptionDefaultSetting.svelte';

	/** Account > Subscriptions (IMM-2957): the user's own Claude subscriptions and the Sign in with Claude dialog. */
</script>

<div class="stack">
	<header>
		<h1>Account</h1>
	</header>
	<PersonalSubscriptions />
	<SubscriptionDefaultSetting />
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}
</style>
