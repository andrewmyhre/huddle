<script lang="ts">
	import { tick } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import { ApiError, problemText, type LabPermissionRequest, type PermissionAnswer } from '$lib/api';
	import type { PermissionRequestedJSON, PermissionResolution } from '$lib/agentEvent';
	import { userDirectory } from '$lib/userDirectory.svelte';

	/**
	 * A permission prompt in the session stream (IMM-2011): the tool call
	 * the agent is holding, with its input, and Allow and Deny while it is
	 * pending. `request` is the stored PermissionRequested; `live` is the same
	 * request in the live view, present only while it can be answered (not
	 * once it is resolved, or its agent ended or lost contact); `resolution`
	 * is how it ended, from the harness's PermissionResolved. A pending prompt
	 * shows when the server's timeout denies it (IMM-2012), and a prompt the
	 * timeout denied says it timed out.
	 */
	let {
		request,
		live,
		resolution,
		stale,
		answer,
		alwaysAllow,
		meID,
		readonly = false,
		answerHref
	}: {
		request: PermissionRequestedJSON;
		live?: LabPermissionRequest;
		resolution?: PermissionResolution;
		/** Why nobody holds this request any more (IMM-2588), when the stream has worked that out: it shows as one line, never with Allow. */
		stale?: string;
		answer?: (requestID: string, a: PermissionAnswer) => Promise<unknown>;
		/** Allow and store a project rule for it (IMM-2417); absent hides Always allow. */
		alwaysAllow?: (requestID: string, suggestionID: string) => Promise<void>;
		/** The signed-in user's id, so their own answer reads "you" (IMM-2202). */
		meID?: string;
		/** IMM-3214: shown, never answered here: a held prompt says to answer it in Sessions (`answerHref`). */
		readonly?: boolean;
		/** The session's page, where a read-only prompt is answered. */
		answerHref?: string;
	} = $props();

	let reason = $state('');
	let sending = $state(false);
	let error: string | null = $state(null);
	const picked = new SvelteSet<string>();

	/** The input, pretty-printed when it is whole JSON. */
	let input = $derived.by(() => {
		const raw = request.input_json ?? '';
		if (request.input_truncated) return raw;
		try {
			return JSON.stringify(JSON.parse(raw), null, 2);
		} catch {
			return raw;
		}
	});

	let pending = $derived(!!live && !live.answered && !resolution);
	// A request the live view holds is never stale, whatever the stream concluded.
	let staleWhy = $derived(!live && !resolution ? (stale ?? '') : '');

	// Always allow (IMM-2417): the rules the server lists for this call, shown
	// before anything is stored.
	let options = $derived(live?.always_allow ?? []);
	let choosing = $state(false);
	let ruleChoice = $state('');
	let chosen = $derived(options.find((o) => o.suggestion_id === ruleChoice) ?? options[0]);

	// A whole-tool rule (IMM-2904): no pattern, so it allows every call to the tool.
	function isWholeTool(o: { rule_content: string; rules?: unknown[] }): boolean {
		return o.rule_content === '' && (o.rules ?? []).length === 0;
	}

	/**
	 * Called before `sending` disables the buttons: a browser moves focus from a button that becomes disabled to the
	 * page, so by the time the answer lands focus is no longer in the prompt. Remember where the person acted.
	 */
	function noteFocus() {
		actedFromPrompt = !!root && root.contains(document.activeElement) && document.activeElement !== document.body;
	}

	function startAlwaysAllow() {
		ruleChoice = options[0]?.suggestion_id ?? '';
		choosing = true;
	}

	async function confirmAlwaysAllow() {
		const id = request.request_id;
		if (!alwaysAllow || !id || !chosen || sending) return;
		noteFocus();
		sending = true;
		error = null;
		try {
			await alwaysAllow(id, chosen.suggestion_id);
			choosing = false;
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) error = 'You do not have permission to add a project rule.';
			else if (e instanceof ApiError && e.status === 409) error = 'This prompt can no longer be answered.';
			else if (e instanceof ApiError) error = problemText(e.problem) || e.message;
			else error = 'Could not send the answer. Please try again.';
			actedFromPrompt = false;
		} finally {
			sending = false;
		}
	}

	function toggle(id: string) {
		if (picked.has(id)) picked.delete(id);
		else picked.add(id);
	}

	async function decide(allow: boolean) {
		const id = request.request_id;
		if (!answer || !id || sending) return;
		noteFocus();
		sending = true;
		error = null;
		const body: PermissionAnswer = { allow };
		if (!allow && reason.trim() !== '') body.message = reason.trim();
		if (allow && picked.size > 0) body.suggestion_ids = [...picked];
		try {
			await answer(id, body);
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) error = 'You do not have permission to answer this prompt.';
			else if (e instanceof ApiError && (e.status === 409 || e.status === 404)) error = 'This prompt can no longer be answered.';
			else if (e instanceof ApiError) error = problemText(e.problem) || e.message;
			else error = 'Could not send the answer. Please try again.';
			actedFromPrompt = false;
		} finally {
			sending = false;
		}
	}

	/** The time the request is denied if nobody answers, in the viewer's clock. */
	let deadline = $derived.by(() => {
		const at = live?.expires_at;
		if (!at) return '';
		const d = new Date(at);
		return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
	});

	// Who answered, by name (IMM-2202).
	$effect(() => {
		if (resolution?.answerer) userDirectory.want([resolution.answerer]);
	});

	/** Resolved, or answered and waiting for the agent: shown as one row until opened (IMM-2416). */
	let resolved = $derived(!!resolution || !!live?.answered || staleWhy !== '');
	let open = $state(false);
	// A prompt that resolves while it is shown collapses, even if it was opened before.
	let stage = $derived(resolution ? 'resolved' : staleWhy ? 'stale' : live?.answered ? 'waiting' : 'pending');

	/**
	 * Answering swaps the Allow and Deny buttons for the one-row outcome, which would drop focus to the page. If
	 * focus was in the prompt when it resolves, it moves to the outcome row, so it stays in the stream (IMM-3105).
	 */
	let root: HTMLElement | undefined = $state();
	let actedFromPrompt = false;
	let wasResolved = false;
	$effect.pre(() => {
		const now = resolved;
		if (now && !wasResolved && root && (actedFromPrompt || (root.contains(document.activeElement) && document.activeElement !== document.body))) {
			actedFromPrompt = false;
			void tick().then(() => {
				const a = document.activeElement;
				if (!a || a === document.body) root?.querySelector<HTMLElement>('button.fold')?.focus();
			});
		}
		wasResolved = now;
	});
	$effect(() => {
		void stage;
		open = false;
	});

	/** The one-row outcome: short, with who answered. */
	function shortOutcome(r: PermissionResolution | undefined): string {
		if (!r) return staleWhy ? staleWhy.charAt(0).toUpperCase() + staleWhy.slice(1) : 'Answer sent, waiting for the agent';
		if (r.answeredBy === 'timeout' && r.outcome === 'denied') return 'Timed out';
		const by = r.answerer
			? ` by ${userDirectory.label(r.answerer, meID)}`
			: r.answeredBy === 'rule'
				? r.rule
					? ` by rule ${r.rule}`
					: ' by a rule'
				: r.answeredBy === 'auto'
					? ' by Auto mode'
					: r.answeredBy === 'auto_edits'
						? ' by Auto-accept edits'
						: '';
		switch (r.outcome) {
			case 'allowed':
				return `Allowed${by}`;
			case 'denied':
				return `Denied${by}`;
			case 'cancelled':
				return 'Cancelled';
			default:
				return 'Closed';
		}
	}

	function outcomeText(r: PermissionResolution): string {
		if (r.answeredBy === 'timeout' && r.outcome === 'denied') {
			return 'Timed out: nobody answered in time, so it was denied.';
		}
		const by = r.answerer
			? ` by ${userDirectory.label(r.answerer, meID)}`
			: r.answeredBy === 'rule' && r.rule
				? ` by rule ${r.rule}`
				: r.answeredBy === 'auto'
					? ' by Auto mode'
					: r.answeredBy === 'auto_edits'
						? ' by Auto-accept edits'
						: '';
		switch (r.outcome) {
			case 'allowed':
				return `Allowed${by}.`;
			case 'denied':
				return `Denied${by}.`;
			case 'cancelled':
				return 'Cancelled before anyone answered.';
			default:
				return 'Closed.';
		}
	}
</script>

<div class="prompt" bind:this={root} data-request={request.request_id} aria-label="Permission prompt">
	{#if resolved}
		<button type="button" class="fold" aria-expanded={open} aria-controls="perm-body-{request.request_id}" onclick={() => (open = !open)}>
			<span class="caret" aria-hidden="true">{open ? '▾' : '▸'}</span>
			<span class="toolname">{request.tool_name || 'a tool'}</span>
			<span class="short" data-outcome={resolution?.outcome ?? (staleWhy ? 'stale' : 'waiting')}>{shortOutcome(resolution)}</span>
		</button>
	{/if}
	{#if !resolved || open}
<div class="body" id="perm-body-{request.request_id}">
	<p class="ask"><strong>The agent wants to run {request.tool_name || 'a tool'}.</strong></p>
	<pre class="input" aria-label="Tool input">{input}</pre>
	{#if request.input_truncated}
		<p class="note" role="note">The input was too long to show in full; this is only its start.</p>
	{/if}

	{#if resolution}
		<p class="outcome" data-outcome={resolution.outcome}>{outcomeText(resolution)}</p>
	{:else if live?.answered}
		<p class="outcome">Answer sent; waiting for the agent.</p>
	{:else if staleWhy}
		<p class="outcome" data-outcome="stale">Not answerable: {staleWhy}.</p>
	{:else if !live}
		<p class="outcome">Not answerable now: the agent is not waiting on it.</p>
	{/if}

	</div>
	{/if}

	{#if pending && readonly}
		<p class="outcome" data-testid="answer-in-sessions">
			Waiting for an answer: answer in {#if answerHref}<a href={answerHref} target="_blank" rel="noopener">Sessions</a>{:else}Sessions{/if}.
		</p>
	{:else if pending}
		{#if (live?.suggestions ?? []).length > 0}
			<fieldset class="rules">
				<legend>With Allow, also</legend>
				<p class="hint">
					A rule you tick applies for the rest of this agent session: to this agent and its sub-agents, whoever
					answers in this session. It lasts while the agent runs and is forgotten once it stops, for
					example after idling.
				</p>
				{#each live?.suggestions ?? [] as sg (sg.id)}
					<label>
						<input type="checkbox" checked={picked.has(sg.id)} onchange={() => toggle(sg.id)} />
						{sg.rule}
					</label>
				{/each}
			</fieldset>
		{/if}
		{#if deadline}
			<p class="deadline">
				If nobody answers by <time datetime={live?.expires_at}>{deadline}</time>, it is denied and the agent is told
				why.
			</p>
		{/if}
		<label class="field">
			<span>Reason, if you deny (the agent is told)</span>
			<input type="text" bind:value={reason} maxlength="2000" aria-label="Deny reason" />
		</label>
		<div class="actions">
			<button type="button" class="button primary" onclick={() => decide(true)} disabled={sending}>Allow</button>
			<button type="button" class="button danger" onclick={() => decide(false)} disabled={sending}>Deny</button>
			{#if alwaysAllow && options.length > 0 && !choosing}
				<button type="button" class="button" onclick={startAlwaysAllow} disabled={sending}>Always allow</button>
			{/if}
		</div>
		{#if choosing && chosen}
			<fieldset class="always" aria-label="Always allow">
				<legend>Always allow in this project</legend>
				{#if options.length > 1}
					{#each options as o (o.suggestion_id)}
						<label>
							<input type="radio" name="always-{request.request_id}" value={o.suggestion_id} bind:group={ruleChoice} />
							<code>{o.rule}</code>
							{#if isWholeTool(o)}<span class="every">(every call to {o.tool_name})</span>{/if}
						</label>
					{/each}
				{:else}
					<p class="rule">
						<code>{chosen.rule}</code>
						{#if isWholeTool(chosen)}<span class="every">(every call to {chosen.tool_name})</span>{/if}
					</p>
				{/if}
				{#if (chosen.rules ?? []).length > 1}
					<p class="hint" data-testid="compound-rules">
						This call runs {chosen.rules?.length} commands in a row. Each is stored as its own rule, so the call is
						allowed again only while every command in it has one.
					</p>
				{/if}
				<p class="hint">
					Allows this call and stores this rule for every session in the project, including ones already
					running, until someone removes it in the project settings.
				</p>
				{#if isWholeTool(chosen)}
					<p class="hint" data-testid="whole-tool-scope">
						This rule has no pattern: once stored, every call to {chosen.tool_name} runs without asking in every
						session of the project, whatever it does.
					</p>
				{/if}
				{#if chosen.tool_name === 'WebFetch' && chosen.rule_content.startsWith('domain:')}
					<p class="hint" data-testid="domain-scope">
						A domain rule covers every address on that host: any path, port and scheme (http as well as https).
					</p>
				{/if}
				{#if chosen.tool_name.startsWith('mcp__')}
					<p class="hint" data-testid="mcp-scope">
						This is one tool of an MCP server. Once stored, it runs without asking in every session of the project,
						even in Auto mode, with the access of whoever connected the server. Other tools of the server still ask.
					</p>
				{/if}
				<div class="actions">
					<button type="button" class="button primary" onclick={confirmAlwaysAllow} disabled={sending}>
						Allow and store rule
					</button>
					<button type="button" class="button" onclick={() => (choosing = false)} disabled={sending}>Cancel</button>
				</div>
			</fieldset>
		{/if}
	{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</div>

<style>
	.prompt {
		margin: 0.25rem 0 0.4rem 2rem;
		padding: 0.5rem 0.75rem;
		border: 1px solid var(--tone-amber);
		border-radius: var(--radius-xs);
		display: grid;
		gap: 0.4rem;
		min-width: 0;
	}

	.body {
		display: grid;
		gap: 0.4rem;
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

	.toolname {
		font-weight: var(--font-semibold);
	}

	.short {
		color: var(--ink-dim);
	}

	.ask,
	.note,
	.outcome {
		margin: 0;
	}

	.note,
	.hint,
	.outcome,
	.deadline {
		color: var(--ink-dim);
	}

	.deadline {
		margin: 0;
		font-size: 0.85rem;
	}

	.hint {
		margin: 0;
		font-size: 0.85rem;
	}

	.input {
		margin: 0;
		padding: 0.5rem;
		max-height: 16rem;
		overflow: auto;
		border-radius: var(--radius-xxs);
		background: var(--surface);
		font-size: 0.8rem;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.rules {
		margin: 0;
		display: grid;
		gap: 0.25rem;
	}

	.always {
		margin: 0;
		display: grid;
		gap: 0.3rem;
	}

	.rule {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.field {
		display: grid;
		gap: 0.2rem;
	}

	.actions {
		display: flex;
		gap: 0.5rem;
		flex-wrap: wrap;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	@media (max-width: 640px) {
		.prompt {
			margin-left: var(--space-xs, 0.4rem);
		}

		.fold {
			min-height: var(--touch, 44px);
			align-items: center;
		}
	}
</style>
