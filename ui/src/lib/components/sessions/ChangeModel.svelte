<script lang="ts">
	import { tick } from 'svelte';
	import type { ProjectProviderChoices } from '$lib/api';
	import { choicesFailure } from '$lib/requestActions';
	import ChangeMenu from './ChangeMenu.svelte';
	import { launchChangeable, modelOptions, runningTurnID, type Conv } from './sessionState';
	import { SUBSCRIPTION_PREFIX, type SessionController } from './sessionController.svelte';

	/**
	 * Change model (IMM-2716), a small text link under the message input (IMM-2790; the Context dialog only shows
	 * the model): its text is the current model, and it opens a menu of the provider and model pairs the project
	 * allows, the current one marked. The server restarts a running session onto the choice, keeping its history
	 * and permission mode, and a stream notice says who changed it. While a turn runs a pick asks first, since the
	 * restart ends that turn and any sub-agent running with it. Not offered for a single-reply session or one that
	 * has ended.
	 *
	 * The owner of a session on an Anthropic provider with no turn running also sees their own Claude subscriptions here (IMM-2968, from the same
	 * choices the new-session form lists): picking one switches the conversation onto it, history kept, and asks first
	 * because there is no way back to a provider. Anyone else, a running session, a session on another kind of provider (its
	 * history may be refused by Anthropic) and a session already on a subscription (which keeps it) are not offered them.
	 */
	let {
		ctrl,
		s,
		meID
	}: {
		ctrl: Pick<SessionController, 'modelChoices' | 'changeModel' | 'switchToSubscription' | 'changingModel' | 'modelError'>;
		s: Conv;
		/** The signed-in person's id; subscriptions are offered only when it is the session's starter. */
		meID?: string;
	} = $props();

	let choices = $state<ProjectProviderChoices | null>(null);
	let loadError: string | null = $state(null);
	let loading = $state(false);
	const CROSS_PROVIDER_NOTE = "Another provider may not accept this conversation's history; if the next reply fails, switch back.";
	// The pair picked and waiting on the running-turn confirmation.
	let pending = $state('');
	let asking = $state(false);
	// Another provider may not take a transcript another one wrote (IMM-2716): said after such a change, and in the confirmation.
	let crossed = $state(false);

	// The session's status after which its model can no longer change (failed, a single reply).
	// A session on a subscription keeps its subscription and model (the server refuses a change, IMM-2958): no menu.
	const changeable = $derived(launchChangeable(s) && !s.session.subscription_id);
	const providerOptions = $derived(choices ? modelOptions(choices, s.session.provider_id, s.session.model) : []);
	// The owner's own subscriptions, for an idle session on a provider only (IMM-2968). The server checks all of it again.
	// Only a session on an Anthropic provider (its history is one Anthropic accepts), with no turn running.
	const canSwitch = $derived(
		!!meID &&
			s.session.created_by === meID &&
			['idle', 'interrupted', 'stopped'].includes(s.session.status) &&
			!s.session.subscription_id &&
			!!choices?.providers.find((p) => p.id === s.session.provider_id)?.anthropic
	);
	const subOptions = $derived(
		canSwitch && choices
			? (choices.subscriptions ?? []).flatMap((sub) =>
					sub.models.map((m) => ({ value: `${SUBSCRIPTION_PREFIX}${sub.id}|${m}`, sub: sub.id, model: m, label: `${sub.name} · ${m}`, current: false }))
				)
			: []
	);
	const options = $derived([...providerOptions, ...subOptions]);
	const pendingSub = $derived(pending.startsWith(SUBSCRIPTION_PREFIX));
	const turnRunning = $derived(runningTurnID(s) !== '' || s.session.status === 'running' || s.session.status === 'queued');
	const pendingCross = $derived(
		!!pending && !pendingSub && providerOptions.find((o) => o.value === pending)?.provider !== providerOptions.find((o) => o.current)?.provider
	);
	let confirmBox: HTMLElement | undefined = $state();

	// Read on each open of the menu, so a model the project allowed since shows without a reload.
	function read() {
		if (loading) return;
		loading = true;
		ctrl
			.modelChoices()
			.then((c) => {
				choices = c;
				loadError = null;
			})
			.catch((e) => (loadError = choicesFailure(e)))
			.finally(() => (loading = false));
	}

	async function apply() {
		asking = false;
		const picked = pending;
		pending = '';
		const so = subOptions.find((x) => x.value === picked);
		if (so) {
			crossed = false;
			await ctrl.switchToSubscription(so.sub, so.model);
			return;
		}
		const o = providerOptions.find((x) => x.value === picked);
		if (!o) return;
		const cross = o.provider !== providerOptions.find((x) => x.current)?.provider;
		crossed = false;
		if (await ctrl.changeModel(o.provider, o.model)) crossed = cross;
	}
	function pick(value: string) {
		pending = value;
		crossed = false;
		if (turnRunning || pendingSub) {
			asking = true;
			void tick().then(() => confirmBox?.focus());
		} else void apply();
	}
</script>

{#if changeable}
	<span class="change" data-testid="change-model">
		<ChangeMenu
			testid="model"
			label={s.session.model}
			menuLabel="Change model"
			{options}
			{loading}
			failure={loadError}
			busy={ctrl.changingModel}
			onopen={read}
			onpick={pick}
		/>
	</span>
	{#if asking}
		<div class="confirm" role="group" aria-label="Change the model?" tabindex="-1" bind:this={confirmBox}>
			{#if pendingSub}
				<p class="ask" data-testid="model-subscription-ask">Switch this conversation onto your Claude subscription? It cannot be undone. The conversation continues from its history and uses your plan from your next message on; if that reply fails, start a new session on the subscription.</p>
			{:else}
				<p class="ask">This ends the current turn and any running sub-agents. The history stays and nothing runs until your next message.</p>
			{/if}
			{#if pendingCross}<p class="dim" data-testid="model-cross-provider">{CROSS_PROVIDER_NOTE}</p>{/if}
			<button type="button" class="button danger" data-testid="model-yes" onclick={apply}>{pendingSub ? 'Switch to subscription' : 'Change model'}</button>
			<button type="button" class="button" data-testid="model-keep" onclick={() => ((asking = false), (pending = ''))}>Keep running</button>
		</div>
	{:else if crossed && !ctrl.modelError}
		<p class="dim note" role="status" data-testid="model-cross-provider">{CROSS_PROVIDER_NOTE}</p>
	{/if}
	{#if ctrl.modelError}<p class="error note" role="alert" data-testid="model-error">{ctrl.modelError}</p>{/if}
{/if}

<style>
	.change {
		display: inline-flex;
		min-width: 0;
		max-width: 100%;
	}

	.note,
	.confirm {
		flex: 1 1 100%;
		order: 10;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}

	.ask {
		flex: 1 1 100%;
		margin: 0;
		font-weight: 600;
	}

	p {
		margin: 0;
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.error {
		color: var(--red);
		font-size: var(--text-s, 0.85rem);
	}

	.button {
		min-height: var(--touch, 44px);
		font: inherit;
		padding: 0 1rem;
		border: var(--edge-control) solid var(--border);
		border-radius: calc(var(--radius-s) * 0.7);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button.danger {
		color: var(--red);
		border-color: currentColor;
	}
</style>
