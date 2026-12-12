<script lang="ts">
	import { FIELD_TYPES, MAX_FIELDS, SUB_FIELD_TYPES, newFieldRow, newSubRow, previewNames, type FieldRow } from '$lib/api/outputFields';

	/**
	 * The Outputs of a prompt step (IMM-3176): the values the step hands to later steps, each with a label and a
	 * type chosen from a list, and a List box that makes it a list of that type (IMM-3274). An object has rows for
	 * its fields. No JSON is typed; the name a
	 * later step reads it by is made from the label and shown under the row.
	 */
	let {
		rows = $bindable(),
		idPrefix,
		disabled = false,
		gate = false
	}: { rows: FieldRow[]; idPrefix: string; disabled?: boolean; gate?: boolean } = $props();

	let live: string | null = $state(null);
	const say = (s: string) => (live = s);

	function add() {
		rows = [...rows, newFieldRow()];
		say(`Output ${rows.length} added.`);
	}
	function remove(i: number) {
		rows = rows.filter((_, j) => j !== i);
		say('Output removed.');
	}
	function move(i: number, d: -1 | 1) {
		const j = i + d;
		if (j < 0 || j >= rows.length) return;
		const next = [...rows];
		[next[i], next[j]] = [next[j], next[i]];
		rows = next;
		say(`Moved to place ${j + 1} of ${rows.length}.`);
	}
	function addSub(r: FieldRow) {
		r.fields = [...r.fields, newSubRow()];
		say(`Item field ${r.fields.length} added.`);
	}
	function removeSub(r: FieldRow, i: number) {
		r.fields = r.fields.filter((_, j) => j !== i);
		say(`Item field ${i + 1} of the output removed.`);
	}
	function moveSub(r: FieldRow, i: number, d: -1 | 1) {
		const j = i + d;
		if (j < 0 || j >= r.fields.length) return;
		const next = [...r.fields];
		[next[i], next[j]] = [next[j], next[i]];
		r.fields = next;
		say(`Item field moved to place ${j + 1} of ${r.fields.length}.`);
	}
	function typeChanged(r: FieldRow, type: string) {
		r.type = type;
		if (type === 'object' && r.fields.length === 0) r.fields = [newSubRow()];
	}
	const names = $derived(previewNames(rows));
</script>

<fieldset class="outputs" aria-describedby="{idPrefix}-outputs-note">
	<legend>Outputs</legend>
	<p class="note" id="{idPrefix}-outputs-note">
		{#if gate}
			Values the person may fill in when they answer, which the steps after the gate can read, such as a decision. Their comment is always kept as the comment. A value they leave empty is stored empty.
		{:else}
			The values this step hands to the steps after it. The agent is asked for exactly these and the step fails if one is missing or of the wrong type.
			An empty text or list is fine. With none, the step returns any values it likes.
		{/if}
	</p>
	{#each rows as r, i (r.key)}
		<div class="row" role="group" aria-label="Output {i + 1}">
			<div class="line">
				<label class="grow">
					<span class="lab">Label</span>
					<input type="text" aria-label="Output {i + 1} label" bind:value={r.label} {disabled} maxlength="100" autocomplete="off" placeholder="For example Issue ids" />
				</label>
				<label>
					<span class="lab">Type</span>
					<select aria-label="Output {i + 1} type" value={r.type} onchange={(e) => typeChanged(r, e.currentTarget.value)} {disabled}>
						{#each FIELD_TYPES as t (t.value)}<option value={t.value}>{t.label}</option>{/each}
					</select>
				</label>
				<label class="check">
					<input type="checkbox" aria-label="Output {i + 1} is a list" bind:checked={r.list} {disabled} />
					<span>List</span>
				</label>
			</div>
			<label class="grow">
				<span class="lab">What it holds (optional, the agent reads it)</span>
				<input type="text" aria-label="Output {i + 1} description" bind:value={r.description} {disabled} maxlength="500" autocomplete="off" />
			</label>
			{#if names[i] !== ''}<p class="name">Later steps read it as <code>output.{names[i]}</code></p>{/if}
			{#if r.type === 'object'}
				<div class="subs" role="group" aria-label="Fields of each item of output {i + 1}">
					<p class="note">The object has these fields, and each item of a list of objects has them.</p>
					{#each r.fields as s, j (s.key)}
						<div class="sub" role="group" aria-label="Item field {j + 1} of output {i + 1}">
							<label class="grow">
								<span class="lab">Field label</span>
								<input type="text" aria-label="Output {i + 1} item field {j + 1} label" bind:value={s.label} {disabled} maxlength="100" autocomplete="off" />
							</label>
							<label>
								<span class="lab">Type</span>
								<select aria-label="Output {i + 1} item field {j + 1} type" value={s.type} onchange={(e) => (s.type = e.currentTarget.value)} {disabled}>
									{#each SUB_FIELD_TYPES as t (t.value)}<option value={t.value}>{t.label}</option>{/each}
								</select>
							</label>
							<label class="check">
								<input type="checkbox" aria-label="Output {i + 1} item field {j + 1} is a list" bind:checked={s.list} {disabled} />
								<span>List</span>
							</label>
							<label class="grow">
								<span class="lab">What it holds (optional)</span>
								<input type="text" aria-label="Output {i + 1} item field {j + 1} description" bind:value={s.description} {disabled} maxlength="500" autocomplete="off" />
							</label>
							<div class="actions">
								<button type="button" class="button" {disabled} aria-label="Move item field {j + 1} of output {i + 1} up" onclick={() => moveSub(r, j, -1)}>Up</button>
								<button type="button" class="button" {disabled} aria-label="Move item field {j + 1} of output {i + 1} down" onclick={() => moveSub(r, j, 1)}>Down</button>
								<button type="button" class="button" {disabled} aria-label="Remove item field {j + 1} of output {i + 1}" onclick={() => removeSub(r, j)}>Remove</button>
							</div>
						</div>
					{/each}
					<div><button type="button" class="button" disabled={disabled || r.fields.length >= MAX_FIELDS} onclick={() => addSub(r)}>Add a field to each item</button></div>
				</div>
			{/if}
			<div class="actions">
				<button type="button" class="button" disabled={disabled || i === 0} aria-label="Move output {i + 1} up" onclick={() => move(i, -1)}>Up</button>
				<button type="button" class="button" disabled={disabled || i === rows.length - 1} aria-label="Move output {i + 1} down" onclick={() => move(i, 1)}>Down</button>
				<button type="button" class="button" {disabled} aria-label="Remove output {i + 1}" onclick={() => remove(i)}>Remove</button>
			</div>
		</div>
	{/each}
	<div><button type="button" class="button" disabled={disabled || rows.length >= MAX_FIELDS} onclick={add}>Add an output</button></div>
	<p class="sr-only" role="status" aria-live="polite">{live ?? ''}</p>
</fieldset>

<style>
	.outputs {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
		margin: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
	}
	.note,
	.name {
		margin: 0;
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}
	.row,
	.subs {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-xs, 0.25rem);
		border: var(--edge-width) dashed var(--border);
		border-radius: var(--radius-xs);
	}
	.check {
		display: flex;
		align-items: end;
		gap: var(--space-xs, 0.25rem);
	}
	.sub {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}
	.line {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-xs, 0.25rem);
	}
	@media (min-width: 560px) {
		.line {
			grid-template-columns: minmax(0, 1fr) auto;
		}
	}
	label {
		display: grid;
		gap: 0.125rem;
		min-width: 0;
	}
	.lab {
		font-size: 0.85em;
		color: var(--ink-dim);
	}
	input,
	select {
		min-height: 44px;
		min-width: 0;
		max-width: 100%;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
	}
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	code {
		overflow-wrap: anywhere;
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
		margin: 0;
	}
</style>
