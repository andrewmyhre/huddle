<script lang="ts">
	import { ApiError, problemText } from '$lib/api';
	import type { SessionController } from './sessionController.svelte';
	import { waitingFor, type Conv } from './sessionState';

	/**
	 * The waiting-for-you bar (IMM-2576), pinned just above the composer with
	 * the rest of the follow-up area, so a prompt or question the agent holds
	 * is in view whatever the scroll position. A permission request shows its
	 * tool and input with Allow and Deny, one tap each; a question names itself
	 * and its button brings its card into view, where the answer controls are.
	 * It presents the waiting state only: how a prompt is allowed (rules, modes)
	 * stays in the prompt itself. Renders nothing when nothing waits.
	 */
	let { ctrl, s }: { ctrl: SessionController; s: Conv } = $props();

	const waiting = $derived(waitingFor(s.view));
	const prompt = $derived(waiting.permissions[0]);
	const question = $derived(prompt ? undefined : waiting.questions[0]);
	const more = $derived(waiting.total - 1);

	let sending = $state(false);
	let error: string | null = $state(null);
	/** The request whose answer was sent (IMM-2588): its buttons stay off until the view drops it, so a second tap cannot 409 or answer the next prompt. */
	let answeredID = $state('');
	const busy = $derived(sending || (!!prompt && answeredID === prompt.request_id));

	// An error belongs to the prompt it came from.
	let shownID = '';
	$effect(() => {
		const id = prompt?.request_id ?? '';
		if (id !== shownID) {
			shownID = id;
			error = null;
		}
	});

	/** The input, whole: it wraps and scrolls, so the owner reads all of a command before Allow. */
	const summary = $derived((prompt?.input_json ?? '').replace(/\s+/g, ' ').trim());

	async function decide(allow: boolean) {
		if (!prompt || busy) return;
		const id = prompt.request_id;
		sending = true;
		error = null;
		try {
			await ctrl.answerPrompt(id, { allow });
			answeredID = id;
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) error = 'You do not have permission to answer this prompt.';
			else if (e instanceof ApiError && (e.status === 409 || e.status === 404)) error = 'This prompt can no longer be answered.';
			else if (e instanceof ApiError) error = problemText(e.problem) || e.message;
			else error = 'Could not send the answer. Please try again.';
		} finally {
			sending = false;
		}
	}

	function show() {
		const id = question?.request_id;
		if (!id) return;
		const el = document.querySelector(`[data-request="${CSS.escape(id)}"]`);
		el?.scrollIntoView?.({ block: 'center' });
	}
</script>

{#if waiting.total > 0}
	<section class="waiting" aria-label="Waiting for you" data-testid="waiting-bar">
		<!-- This bar is where waiting shows (the stream status stays silent then, IMM-2854); it is the action surface. -->
		{#if more > 0}<div class="head"><span class="more">+{more} more</span></div>{/if}
		{#if prompt}
			<div class="what" data-testid="waiting-what">
				<span class="tool">{prompt.tool_name || 'A tool'}</span>{#if summary}<code class="input full" data-testid="waiting-input">{summary}</code>{/if}
			</div>
			{#if prompt.input_truncated}<p class="cut" role="note" data-testid="waiting-cut">The input was too long to show in full; this is only its start.</p>{/if}
			<div class="actions">
				<button type="button" class="button primary" onclick={() => decide(true)} disabled={busy}>Allow</button>
				<button type="button" class="button danger" onclick={() => decide(false)} disabled={busy}>Deny</button>
			</div>
		{:else if question}
			<p class="what" data-testid="waiting-what">
				<span class="input">{question.questions[0]?.question || 'The agent has a question'}</span>
			</p>
			<div class="actions">
				<button type="button" class="button primary" onclick={show}>Answer</button>
			</div>
		{/if}
		{#if error}<p class="error" role="alert">{error}</p>{/if}
	</section>
{/if}

<style>
	.waiting {
		display: grid;
		gap: 0.4rem;
		padding: 0.5rem 0.75rem;
		border: 2px solid var(--tone-amber);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--tone-amber) 16%, var(--page));
	}

	.head {
		display: flex;
		gap: 0.5rem;
		align-items: baseline;
	}

	.more {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.what {
		display: flex;
		gap: 0.5rem;
		align-items: baseline;
		flex-wrap: wrap;
		margin: 0;
		min-width: 0;
	}

	.tool {
		flex: none;
		font-weight: var(--font-semibold, 600);
	}

	.input {
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		font-family: monospace;
		color: var(--ink-dim);
	}

	.input.full {
		flex: 1 1 100%;
		margin: 0;
		max-height: 7.5rem;
		overflow: auto;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		text-overflow: clip;
		font-size: var(--text-s, 0.85rem);
	}

	.cut {
		margin: 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.actions {
		display: flex;
		gap: 0.5rem;
	}

	.actions .button {
		flex: 1 1 0;
		min-height: var(--touch, 44px);
	}

	.error {
		margin: 0;
		color: var(--red);
		font-size: var(--text-s, 0.85rem);
	}
</style>
