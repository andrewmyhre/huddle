<script lang="ts">
	import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';

	type SnapStep = { id: string; answers?: { id: string; label: string; condition?: string }[] | null; output_fields?: { name: string; label: string; type: string; list?: boolean }[] | null };

	/**
	 * The "Waiting for you" card of an approval gate (IMM-3179, ADR 0005 4.7): the message and the outputs it shows,
	 * both as they were when the run reached the gate, then (for someone who may run workflows) a button per answer, a
	 * comment, and a field for each value the gate declares. Choosing an answer sends the form; the first answer wins.
	 * A reader sees the same card without the form. A list of objects is not asked for here (it is stored empty).
	 */
	let {
		gate,
		step,
		canAnswer = false,
		busy = false,
		error = null,
		where = '',
		onanswer
	}: {
		gate: WorkflowRunStep;
		step: SnapStep | undefined;
		canAnswer?: boolean;
		busy?: boolean;
		error?: string | null;
		/** The child run the gate is in, named when it is not the run on the page (IMM-3179). */
		where?: string;
		onanswer: (answerID: string, comment: string, output: Record<string, unknown>) => void;
	} = $props();

	const request = $derived((gate.request ?? {}) as { message?: string; outputs?: { path: string; value: unknown }[]; truncated?: boolean });
	const fields = $derived((step?.output_fields ?? []).filter((f) => f.type !== 'object' && f.type !== 'object_list' && !(f.type === 'yes_no' && f.list)));
	const answers = $derived(step?.answers ?? []);
	let comment = $state('');
	let values: Record<string, string> = $state({});
	let flags: Record<string, boolean> = $state({});

	/** IMM-3274: a list of text or numbers (the legacy text_list too), asked for as one value per line. */
	const isList = (f: { type: string; list?: boolean }) => !!f.list || f.type === 'text_list';
	const show = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v, null, 2));
	const nameOf = (path: string) => path.replace(/^steps\./, '').replace('.output', ': ').replace(/: $/, '').replace(/\./g, ' › ');

	function send(answerID: string) {
		const output: Record<string, unknown> = {};
		for (const f of fields) {
			const raw = values[f.name] ?? '';
			if (isList(f)) {
				const lines = raw.split('\n').map((l) => l.trim()).filter((l) => l !== '');
				output[f.name] = f.type === 'number' ? lines.map(Number).filter((n) => Number.isFinite(n)) : lines;
			} else if (f.type === 'yes_no') output[f.name] = flags[f.name] ?? false;
			else if (f.type === 'number') {
				if (raw.trim() !== '' && Number.isFinite(Number(raw))) output[f.name] = Number(raw);
			} else if (raw !== '') output[f.name] = raw;
		}
		onanswer(answerID, comment.trim(), output);
	}
</script>

<section class="gate" data-testid="gate-card" aria-labelledby="gate-{gate.id}-title">
	<h3 id="gate-{gate.id}-title">{canAnswer ? 'Waiting for you' : 'Waiting for approval'}: {gate.step_name}{where ? ` (in ${where})` : ''}</h3>
	{#if request.message}<p class="message" data-testid="gate-message">{request.message}</p>{/if}
	{#if (request.outputs ?? []).length > 0}
		<div class="shown" data-testid="gate-outputs">
			{#each request.outputs ?? [] as o (o.path)}
				<details open>
					<summary>{nameOf(o.path)}</summary>
					<pre>{o.value === null || o.value === undefined ? '(nothing yet)' : show(o.value)}</pre>
				</details>
			{/each}
			{#if request.truncated}<p class="note">Some values were too large to show here.</p>{/if}
		</div>
	{/if}
	{#if canAnswer}
		<div class="form">
			<label class="field">Comment (optional)
				<textarea rows="3" maxlength="10000" bind:value={comment} disabled={busy}></textarea>
			</label>
			{#each fields as f (f.name)}
				{#if isList(f)}
					<label class="field">{f.label} (one per line)
						<textarea rows="3" value={values[f.name] ?? ''} oninput={(e) => (values[f.name] = e.currentTarget.value)} disabled={busy}></textarea>
					</label>
				{:else if f.type === 'yes_no'}
					<label class="check"><input type="checkbox" checked={flags[f.name] ?? false} onchange={(e) => (flags[f.name] = e.currentTarget.checked)} disabled={busy} /> {f.label}</label>
				{:else}
					<label class="field">{f.label}
						<input type={f.type === 'number' ? 'number' : 'text'} value={values[f.name] ?? ''} oninput={(e) => (values[f.name] = e.currentTarget.value)} disabled={busy} />
					</label>
				{/if}
			{/each}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
			<div class="answers" role="group" aria-label="Answer {gate.step_name}">
				{#each answers as a (a.id)}
					<button type="button" class="button" disabled={busy} onclick={() => send(a.id)} title={a.condition || undefined}>{a.label}</button>
				{/each}
			</div>
		</div>
	{:else}
		<p class="note">You can read this run but not answer it: answering needs permission to run workflows in this project.</p>
	{/if}
</section>

<style>
	.gate {
		display: grid;
		gap: var(--space-s, 0.5rem);
		padding: var(--space-m, 0.75rem);
		border: 2px solid var(--accent);
		border-radius: var(--radius-xs);
		min-width: 0;
	}
	h3,
	p {
		margin: 0;
	}
	.message {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.note {
		color: var(--ink-dim);
		font-size: 0.85rem;
	}
	.shown {
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	summary {
		display: flex;
		align-items: center;
		min-height: 44px;
	}
	pre {
		margin: 0;
		overflow-x: auto;
		max-width: 100%;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.form {
		display: grid;
		gap: var(--space-s, 0.5rem);
	}
	.field {
		display: grid;
		gap: 2px;
	}
	.field input,
	.field textarea {
		font: inherit;
		box-sizing: border-box;
		width: 100%;
		min-height: 44px;
	}
	.check {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.5rem);
		min-height: 44px;
	}
	.answers {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
</style>
