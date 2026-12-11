<script lang="ts">
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { untrack } from 'svelte';
	import { ApiError, problemText, type LabQuestionRequest, type QuestionReply } from '$lib/api';
	import type { QuestionAskedJSON, QuestionResolution } from '$lib/agentEvent';

	/**
	 * An agent's questions in the session stream (IMM-2015): one card per
	 * question, stepped through as a carousel, each with its options, a field
	 * for your own answer and None of these / discuss. `asked` is the stored
	 * QuestionAsked, so the question stays in the history once it is answered;
	 * `live` is the same question in the live view, present only while it can
	 * be answered; `resolution` is how it ended, from the harness's
	 * QuestionAnswered, which every viewer of the session reads (IMM-2016).
	 * A pending question shows when the server's timeout answers it for
	 * nobody (IMM-2177), and one the timeout answered says it timed out.
	 */
	let {
		asked,
		live,
		resolution,
		answer,
		meID,
		readonly = false,
		answerHref
	}: {
		asked: QuestionAskedJSON;
		live?: LabQuestionRequest;
		resolution?: QuestionResolution;
		answer?: (requestID: string, replies: QuestionReply[]) => Promise<void>;
		/** The signed-in user's id, so their own answer reads "you" (IMM-2202). */
		meID?: string;
		/** IMM-3214: shown, never answered here: the options are listed and a held question says to answer it in Sessions (`answerHref`). */
		readonly?: boolean;
		/** The session's page, where a read-only question is answered. */
		answerHref?: string;
	} = $props();

	/** The value of a single-select question's own-answer and discuss choices. */
	const OWN = '\u0000own';
	const DISCUSS = '\u0000discuss';

	type Draft = { choice: string; picked: string[]; custom: string; discuss: boolean };

	let questions = $derived(
		(asked.questions ?? []).map((q) => ({
			question: q.question ?? '',
			header: q.header ?? '',
			multi: q.multi_select ?? false,
			options: (q.options ?? []).map((o) => ({ label: o.label ?? '', description: o.description ?? '' }))
		}))
	);

	let index = $state(0);
	const blank = (): Draft => ({ choice: '', picked: [], custom: '', discuss: false });
	// A stored question never changes, so its drafts are made once.
	let drafts: Draft[] = $state(untrack(() => (asked.questions ?? []).map(blank)));
	let sending = $state(false);
	let error: string | null = $state(null);

	let pending = $derived(!!live && !live.answered && !resolution);
	let timedOut = $derived(resolution?.answeredBy === 'timeout');
	// Who answered, by name (IMM-2202).
	$effect(() => {
		if (resolution?.answerer) userDirectory.want([resolution.answerer]);
	});

	/** Resolved, or answered and waiting for the agent: shown as one row until opened (IMM-2416). */
	let resolved = $derived(!!resolution || !!live?.answered);
	let open = $state(false);
	// A question that resolves while it is shown collapses, even if it was opened before.
	let stage = $derived(resolution ? 'resolved' : live?.answered ? 'waiting' : 'pending');
	$effect(() => {
		void stage;
		open = false;
	});

	/** The first question's first line, for the one-row summary. */
	let headline = $derived.by(() => {
		const first = questions[0]?.question.split('\n')[0].trim() ?? '';
		const more = questions.length > 1 ? ` (+${questions.length - 1} more)` : '';
		return (first || 'A question') + more;
	});

	/** The one-row outcome: short, with who answered. */
	let shortOutcome = $derived.by(() => {
		if (!resolution) return 'Answer sent, waiting for the agent';
		if (timedOut) return 'Timed out';
		if (resolution.outcome === 'answered') {
			return `Answered${resolution.answerer ? ` by ${userDirectory.label(resolution.answerer, meID)}` : ''}`;
		}
		if (resolution.outcome === 'cancelled') return 'Cancelled';
		return 'Closed';
	});

	/** The time the question times out if nobody answers, in the viewer's clock. */
	let deadline = $derived.by(() => {
		const at = live?.expires_at;
		if (!at || !pending) return '';
		const d = new Date(at);
		return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
	});

	function draft(i: number): Draft {
		return drafts[i] ?? blank();
	}

	/** The reply a draft sends, or null while it says nothing yet. */
	function replyOf(i: number): QuestionReply | null {
		const q = questions[i];
		const d = draft(i);
		const custom = d.custom.trim();
		if (!q.multi) {
			if (d.choice === DISCUSS) return custom ? { discuss: true, custom } : { discuss: true };
			if (d.choice === OWN) return custom ? { custom } : null;
			return d.choice ? { selected: [d.choice] } : null;
		}
		if (d.discuss) return custom ? { discuss: true, custom } : { discuss: true };
		// Picked options in the question's own order, then your own answer.
		const selected = q.options.map((o) => o.label).filter((l) => d.picked.includes(l));
		if (selected.length === 0 && !custom) return null;
		const r: QuestionReply = {};
		if (selected.length > 0) r.selected = selected;
		if (custom) r.custom = custom;
		return r;
	}

	let ready = $derived(questions.length > 0 && questions.every((_, i) => replyOf(i) !== null));

	function toggle(i: number, label: string) {
		const d = draft(i);
		d.picked = d.picked.includes(label) ? d.picked.filter((l) => l !== label) : [...d.picked, label];
	}

	async function send() {
		const id = asked.request_id;
		if (!answer || !id || sending || !ready) return;
		const replies = questions.map((_, i) => replyOf(i)!);
		sending = true;
		error = null;
		try {
			await answer(id, replies);
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) error = 'You do not have permission to answer this question.';
			else if (e instanceof ApiError && (e.status === 409 || e.status === 404)) error = 'This question can no longer be answered.';
			else if (e instanceof ApiError) error = problemText(e.problem) || e.message;
			else error = 'Could not send the answer. Please try again.';
		} finally {
			sending = false;
		}
	}

	function answerText(a: QuestionResolution['answers'][number]): string {
		if (a.discuss) return a.custom ? `None of these / discuss: ${a.custom}` : 'None of these / discuss';
		return [...a.selected, ...(a.custom ? [a.custom] : [])].join(', ') || a.answer;
	}

	function time(iso: string): string {
		const d = new Date(iso);
		return Number.isNaN(d.getTime()) ? iso : d.toLocaleTimeString();
	}

	let q = $derived(questions[Math.min(index, Math.max(questions.length - 1, 0))]);
	let at = $derived(Math.min(index, Math.max(questions.length - 1, 0)));
</script>

<div class="questions" data-request={asked.request_id} aria-label="Agent question">
	{#if resolved}
		<button type="button" class="fold" aria-expanded={open} aria-controls="ask-body-{asked.request_id}" onclick={() => (open = !open)}>
			<span class="caret" aria-hidden="true">{open ? '▾' : '▸'}</span>
			<span class="headline">{headline}</span>
			<span class="short" data-outcome={resolution?.outcome ?? 'waiting'}>{shortOutcome}</span>
		</button>
	{/if}
	{#if !resolved || open}
<div class="body" id="ask-body-{asked.request_id}">
	<p class="ask">
		<strong>The agent asks {questions.length === 1 ? 'a question' : `${questions.length} questions`}.</strong>
	</p>

	{#if resolution}
		<ol class="answered" aria-label="Answers">
			{#each questions as qq, i (i)}
				{@const a = resolution.answers[i]}
				<li>
					{#if qq.header}<span class="chip">{qq.header}</span>{/if}
					<p class="text">{qq.question}</p>
					{#if timedOut}<p class="reply none">No answer</p>{:else if a}<p class="reply">{answerText(a)}</p>{/if}
				</li>
			{/each}
		</ol>
		<p class="outcome" data-outcome={resolution.outcome}>
			{#if timedOut}
				Timed out: nobody answered in time, so the agent was told to go on without an answer.
			{:else if resolution.outcome === 'answered'}
				Answered{resolution.answerer ? ` by ${userDirectory.label(resolution.answerer, meID)}` : ''} at {time(resolution.at)}.
			{:else if resolution.outcome === 'cancelled'}
				Cancelled before anyone answered.
			{:else}
				Closed.
			{/if}
		</p>
	{:else if q}
		{@const d = draft(at)}
		<div class="card" role="group" aria-label={`Question ${at + 1} of ${questions.length}`}>
			<div class="card-head">
				{#if q.header}<span class="chip">{q.header}</span>{/if}
				<span class="count">{at + 1} of {questions.length}</span>
			</div>
			<p class="text">{q.question}</p>
			{#if readonly}
				<ul class="options" aria-label="Options">
					{#each q.options as o (o.label)}
						<li><span class="label">{o.label}</span>{#if o.description}<span class="desc">{o.description}</span>{/if}</li>
					{/each}
				</ul>
			{:else}
			<fieldset class="choices" disabled={!pending || sending}>
				<legend class="sr">{q.multi ? 'Pick any that apply' : 'Pick one'}</legend>
				{#if q.multi}
					{#each q.options as o (o.label)}
						<label class="choice">
							<input
								type="checkbox"
								checked={d.picked.includes(o.label)}
								disabled={d.discuss}
								onchange={() => toggle(at, o.label)}
							/>
							<span><span class="label">{o.label}</span>{#if o.description}<span class="desc">{o.description}</span>{/if}</span>
						</label>
					{/each}
					<label class="choice">
						<input type="checkbox" checked={d.discuss} onchange={() => (d.discuss = !d.discuss)} />
						<span><span class="label">None of these / discuss</span></span>
					</label>
				{:else}
					{#each q.options as o (o.label)}
						<label class="choice">
							<input type="radio" name={`q-${asked.request_id}-${at}`} checked={d.choice === o.label} onchange={() => (d.choice = o.label)} />
							<span><span class="label">{o.label}</span>{#if o.description}<span class="desc">{o.description}</span>{/if}</span>
						</label>
					{/each}
					<label class="choice">
						<input type="radio" name={`q-${asked.request_id}-${at}`} checked={d.choice === OWN} onchange={() => (d.choice = OWN)} />
						<span><span class="label">My own answer</span></span>
					</label>
					<label class="choice">
						<input type="radio" name={`q-${asked.request_id}-${at}`} checked={d.choice === DISCUSS} onchange={() => (d.choice = DISCUSS)} />
						<span><span class="label">None of these / discuss</span></span>
					</label>
				{/if}
				<label class="field">
					<span>{(q.multi ? d.discuss : d.choice === DISCUSS) ? 'A note, if you like' : q.multi ? 'Your own answer, as well or instead' : 'Your own answer'}</span>
					<input
						type="text"
						bind:value={d.custom}
						maxlength="2000"
						aria-label="Your own answer"
						onfocus={() => {
							if (!q.multi && d.choice !== DISCUSS) d.choice = OWN;
						}}
					/>
				</label>
			</fieldset>
			{/if}
		</div>

		{#if questions.length > 1}
			<div class="nav">
				<button type="button" class="button" onclick={() => (index = at - 1)} disabled={at === 0}>Previous</button>
				<span class="dots" aria-hidden="true">
					{#each questions as _, i (i)}
						<span class="dot" data-current={i === at} data-done={pending && replyOf(i) !== null}></span>
					{/each}
				</span>
				<button type="button" class="button" onclick={() => (index = at + 1)} disabled={at === questions.length - 1}>Next</button>
			</div>
		{/if}

		{#if live?.answered}
			<p class="outcome">Answer sent; waiting for the agent.</p>
		{:else if !live}
			<p class="outcome">Not answerable now: the agent is not waiting on it.</p>
		{/if}

		{#if deadline}
			<p class="deadline">
				If nobody answers by <time datetime={live?.expires_at}>{deadline}</time>, it times out and the agent is told nobody
				answered.
			</p>
		{/if}

		{#if pending && readonly}
			<p class="outcome" data-testid="answer-in-sessions">
				Waiting for an answer: answer in {#if answerHref}<a href={answerHref} target="_blank" rel="noopener">Sessions</a>{:else}Sessions{/if}.
			</p>
		{:else if pending}
			<div class="actions">
				<button type="button" class="button primary" onclick={send} disabled={!ready || sending}>
					{sending ? 'Sending…' : questions.length === 1 ? 'Send answer' : 'Send answers'}
				</button>
				{#if !ready}<span class="hint">Answer every question to send.</span>{/if}
			</div>
		{/if}
	{/if}
	</div>
	{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</div>

<style>
	.questions {
		margin: 0.25rem 0 0.4rem 2rem;
		padding: 0.5rem 0.75rem;
		border: 1px solid var(--tone-blue);
		border-radius: var(--radius-xs);
		display: grid;
		gap: 0.5rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	@media (max-width: 480px) {
		.questions {
			margin-left: 0;
		}
	}

	.body {
		display: grid;
		gap: 0.5rem;
		min-width: 0;
	}

	.fold {
		display: flex;
		gap: 0.5rem;
		align-items: baseline;
		flex-wrap: wrap;
		min-height: 2.25rem;
		font: inherit;
		text-align: left;
		padding: 0;
		border: none;
		background: none;
		color: inherit;
		cursor: pointer;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.fold:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.headline {
		font-weight: var(--font-semibold);
	}

	.short {
		color: var(--ink-dim);
	}

	@media (max-width: 640px) {
		.fold {
			min-height: var(--touch, 44px);
			align-items: center;
		}
	}

	.ask,
	.text,
	.reply,
	.outcome {
		margin: 0;
	}

	.outcome,
	.hint,
	.count,
	.desc,
	.deadline,
	.reply.none {
		color: var(--ink-dim);
	}

	.deadline {
		margin: 0;
		font-size: 0.85rem;
	}

	.card {
		display: grid;
		gap: 0.4rem;
		padding: 0.5rem;
		border-radius: var(--radius-xxs);
		background: var(--surface);
		min-width: 0;
	}

	.card-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 0.5rem;
	}

	.chip {
		justify-self: start;
		font-size: 0.8rem;
		padding: 0.05rem 0.45rem;
		border-radius: 999px;
		border: var(--edge-control) solid var(--border);
	}

	.text {
		font-weight: var(--font-semibold);
	}

	.choices {
		margin: 0;
		padding: 0;
		border: none;
		display: grid;
		gap: 0.25rem;
		min-width: 0;
	}

	.choice {
		display: flex;
		align-items: flex-start;
		gap: 0.5rem;
		min-height: 2.25rem;
		padding: 0.25rem 0;
		cursor: pointer;
	}

	.choice input {
		margin-top: 0.2rem;
		flex: none;
	}

	.choice > span {
		display: grid;
		min-width: 0;
	}

	.desc {
		font-size: 0.85rem;
	}

	/* IMM-3214: the read-only list of options, in place of the inputs. */
	.options {
		display: grid;
		gap: 0.25rem;
		margin: 0;
		padding-left: 1.25rem;
	}

	.options li {
		display: grid;
		min-width: 0;
	}

	.field {
		display: grid;
		gap: 0.2rem;
		font-size: 0.9rem;
	}

	.field input {
		font: inherit;
		color: inherit;
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
	}

	.nav,
	.actions {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		flex-wrap: wrap;
	}

	.dots {
		display: flex;
		gap: 0.3rem;
	}

	.dot {
		width: 0.5rem;
		height: 0.5rem;
		border-radius: 999px;
		background: color-mix(in srgb, currentColor 25%, transparent);
	}

	.dot[data-current='true'] {
		background: var(--tone-blue);
	}

	.dot[data-done='true'] {
		outline: 1px solid var(--tone-green);
	}

	.answered {
		margin: 0;
		padding-left: 1.2rem;
		display: grid;
		gap: 0.4rem;
	}

	.answered li {
		display: grid;
		gap: 0.15rem;
	}

	.reply {
		color: var(--tone-green);
	}

	.button {
		font: inherit;
		min-height: 2.25rem;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.button.primary {
		background: var(--accent);
		color: var(--text-on-accent);
		border-color: transparent;
	}

	.sr {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip: rect(0 0 0 0);
		white-space: nowrap;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}
</style>
