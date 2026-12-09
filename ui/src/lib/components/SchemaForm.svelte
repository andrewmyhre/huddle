<script lang="ts">
	import type { Snippet } from 'svelte';
	import OptionSelect from '$lib/components/OptionSelect.svelte';
	import type { OptionItem, OptionLoader } from '$lib/api/integrations';
	import {
		draftsOf,
		draftsToText,
		emptyDraft,
		fieldErrorsFrom,
		fieldsOf,
		initialValues,
		rowsFromDrafts,
		SchemaFormError,
		toBody,
		validateRowsText,
		type FormField,
		type RowDraft
	} from '$lib/integrationSchema';

	/**
	 * A settings form drawn from one integration level's JSON Schema (IMM-3025),
	 * shared by the organization's Integrations screen and the project's tab.
	 * Public values are prefilled from `config`; a secret input (a `writeOnly`
	 * property) is always empty, shows a "Stored" hint when `secretsSet` names it,
	 * and an empty one keeps the stored value; a `readOnly` property is shown, never
	 * an input. `onsave` gets the request body; the server validates it again.
	 *
	 * An object property of plain properties (or of objects of them) is a labelled
	 * fieldset of typed inputs; empty optional values are left out of the body.
	 * An array of objects is a row editor (add, remove, one input per item
	 * property) with a "view as JSON" toggle that is validated as you type. A
	 * property with `x-options` is a select fed by `optionLoader`; with no loader,
	 * or when it fails, it is a text input. Placeholders come from `examples`.
	 * `serverError` is the server's refusal text from the last save: the failures
	 * it places are shown under their field.
	 */
	let {
		schema,
		config = {},
		secretsSet = [],
		idPrefix,
		label,
		busy = false,
		submitLabel = 'Save',
		onsave,
		oncancel,
		optionLoader,
		serverError = null,
		children
	}: {
		schema: Record<string, unknown>;
		config?: Record<string, unknown>;
		secretsSet?: string[];
		idPrefix: string;
		label: string;
		busy?: boolean;
		submitLabel?: string;
		onsave: (body: { config: Record<string, unknown>; secrets?: Record<string, string> }) => void;
		oncancel?: () => void;
		optionLoader?: OptionLoader;
		serverError?: string | null;
		children?: Snippet;
	} = $props();

	const fields = $derived(fieldsOf(schema));
	// svelte-ignore state_referenced_locally
	let values = $state<Record<string, string | boolean>>(initialValues(fieldsOf(schema), config));
	let secrets = $state<Record<string, string>>({});
	let problem: string | null = $state(null);

	// The row editors' drafts, and which fields are showing their JSON instead.
	// svelte-ignore state_referenced_locally
	let drafts = $state<Record<string, RowDraft[]>>(
		Object.fromEntries(fieldsOf(schema).filter((f) => f.kind === 'rows').map((f) => [f.name, draftsOf(f.items ?? [], config?.[f.name])]))
	);
	let asJson = $state<Record<string, boolean>>({});
	let toggleProblem = $state<Record<string, string>>({});

	const isSet = (name: string) => secretsSet.includes(name);
	const serverErrors = $derived(fieldErrorsFrom(serverError, fields));
	const jsonProblem = (f: FormField) => (asJson[f.name] ? validateRowsText(f, String(values[f.name] ?? '')) : null);
	const fieldProblem = (f: FormField) => toggleProblem[f.name] ?? jsonProblem(f) ?? serverErrors[f.name] ?? null;

	// One load per source, shared by every row; `force` is the Retry button.
	const loaded = new Map<string, Promise<OptionItem[]>>();
	function optionsFor(source: string, force = false): Promise<OptionItem[]> {
		if (!optionLoader) return Promise.reject(new Error('no option source'));
		let p = loaded.get(source);
		if (!p || force) {
			p = optionLoader(source);
			loaded.set(source, p);
			p.catch(() => loaded.delete(source));
		}
		return p;
	}
	const loaderFor = (f: FormField) => (optionLoader && f.optionSource ? (force?: boolean) => optionsFor(f.optionSource as string, force) : undefined);

	function toggleJson(f: FormField) {
		delete toggleProblem[f.name];
		if (!asJson[f.name]) {
			try {
				values[f.name] = draftsToText(f, drafts[f.name] ?? []);
			} catch (err) {
				if (!(err instanceof SchemaFormError)) throw err;
				toggleProblem[f.name] = err.message;
				return;
			}
			asJson[f.name] = true;
			return;
		}
		const text = String(values[f.name] ?? '');
		const bad = validateRowsText(f, text);
		if (bad) {
			toggleProblem[f.name] = `Fix the JSON before going back to rows: ${bad}`;
			return;
		}
		drafts[f.name] = text.trim() === '' ? [] : draftsOf(f.items ?? [], JSON.parse(text));
		asJson[f.name] = false;
	}

	function submit(e: Event) {
		e.preventDefault();
		problem = null;
		try {
			for (const f of fields) {
				if (f.kind !== 'rows') continue;
				if (asJson[f.name]) {
					const bad = validateRowsText(f, String(values[f.name] ?? ''));
					if (bad) throw new SchemaFormError(bad);
				} else values[f.name] = JSON.stringify(rowsFromDrafts(f, drafts[f.name] ?? []));
			}
			onsave(toBody(fields, values, secrets));
		} catch (err) {
			if (err instanceof SchemaFormError) problem = err.message;
			else throw err;
		}
	}
</script>

{#snippet node(f: FormField, path: string)}
	{@const nid = `${idPrefix}-${path.replaceAll('/', '-')}`}
	{#if f.kind === 'object'}
		<fieldset class="rows" aria-describedby={f.description ? `${nid}-note` : undefined}>
			<legend>{f.label}</legend>
			{#if f.description}<p class="field-note" id="{nid}-note">{f.description}</p>{/if}
			{#each f.children ?? [] as c (c.name)}
				{@render node(c, `${path}/${c.name}`)}
			{/each}
		</fieldset>
	{:else}
		<div class="cell">
			{#if f.kind === 'boolean'}
				<label class="check" for={nid}>
					<input id={nid} type="checkbox" checked={values[path] === true} onchange={(e) => (values[path] = e.currentTarget.checked)} />
					<span>{f.label}</span>
				</label>
			{:else}
				<label class="sub" for={nid}>{f.label}</label>
				{#if f.kind === 'select'}
					<select id={nid} required={f.required} value={String(values[path] ?? '')} onchange={(e) => (values[path] = e.currentTarget.value)} aria-invalid={serverErrors[path] ? true : undefined} aria-describedby="{nid}-err">
						{#if !f.required}<option value="">Not set</option>{/if}
						{#each f.options as o (o)}<option value={o}>{o}</option>{/each}
					</select>
				{:else if f.optionSource}
					<OptionSelect id={nid} value={String(values[path] ?? '')} load={loaderFor(f)} required={f.required} placeholder={f.examples[0] ?? ''} invalid={!!serverErrors[path]} describedby="{nid}-err" onchange={(v) => (values[path] = v)} />
				{:else}
					<input
						id={nid}
						type={f.kind === 'text' ? 'text' : 'number'}
						step={f.kind === 'integer' ? '1' : 'any'}
						autocomplete="off"
						value={String(values[path] ?? '')}
						oninput={(e) => (values[path] = e.currentTarget.value)}
						placeholder={f.examples[0] ?? ''}
						aria-invalid={serverErrors[path] ? true : undefined}
						aria-describedby="{nid}-err"
						required={f.required}
						maxlength={f.maxLength}
						min={f.minimum}
						max={f.maximum}
					/>
				{/if}
			{/if}
			{#if f.description}<p class="field-note">{f.description}</p>{/if}
			<p class="field-error" id="{nid}-err">{serverErrors[path] ?? ''}</p>
		</div>
	{/if}
{/snippet}

<form class="schema-form" onsubmit={submit} aria-label={label}>
	{#each fields as f (f.name)}
		<div class="field">
			{#if f.serverSet}
				<span class="label">{f.label}</span>
				<p class="readonly">
					{#if config[f.name] !== undefined && config[f.name] !== null && config[f.name] !== ''}<code>{String(config[f.name])}</code>{:else}Set by Huddle when the account is connected.{/if}
				</p>
			{:else if f.secret}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<input
					id="{idPrefix}-{f.name}"
					type="password"
					autocomplete="new-password"
					bind:value={secrets[f.name]}
					placeholder={isSet(f.name) ? 'Stored. Leave empty to keep it.' : ''}
					required={f.required && !isSet(f.name)}
					maxlength={f.maxLength}
				/>
				{#if isSet(f.name)}<p class="field-note">A value is stored and is never shown.</p>{/if}
			{:else if f.kind === 'boolean'}
				<label class="check" for="{idPrefix}-{f.name}">
					<input id="{idPrefix}-{f.name}" type="checkbox" checked={values[f.name] === true} onchange={(e) => (values[f.name] = e.currentTarget.checked)} />
					<span>{f.label}</span>
				</label>
			{:else if f.kind === 'select'}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<select id="{idPrefix}-{f.name}" value={String(values[f.name] ?? '')} onchange={(e) => (values[f.name] = e.currentTarget.value)} required={f.required}>
					{#if !f.required}<option value="">Not set</option>{/if}
					{#each f.options as o (o)}<option value={o}>{o}</option>{/each}
				</select>
			{:else if f.kind === 'object'}
				{@render node(f, f.name)}
			{:else if f.kind === 'rows'}
				<fieldset class="rows" aria-describedby={f.description ? `${idPrefix}-${f.name}-note` : undefined}>
					<legend>{f.label}</legend>
					{#if asJson[f.name]}
						<label class="sub" for="{idPrefix}-{f.name}-json">{f.label} (JSON)</label>
						<textarea
							id="{idPrefix}-{f.name}-json"
							rows="8"
							autocomplete="off"
							spellcheck="false"
							bind:value={values[f.name] as string}
							aria-invalid={jsonProblem(f) ? true : undefined}
							aria-describedby="{idPrefix}-{f.name}-err"
						></textarea>
					{:else}
						{#each drafts[f.name] ?? [] as row, i (i)}
							<div class="row" role="group" aria-label="{f.label} row {i + 1}">
								{#each f.items ?? [] as it (it.name)}
									{@const iid = `${idPrefix}-${f.name}-${i}-${it.name}`}
									<div class="cell">
										{#if it.kind === 'boolean'}
											<label class="check" for={iid}>
												<input id={iid} type="checkbox" checked={row[it.name] === true} onchange={(e) => (row[it.name] = e.currentTarget.checked)} />
												<span>{it.label}</span>
											</label>
										{:else}
											<label class="sub" for={iid}>{it.label}</label>
											{#if it.kind === 'select'}
												<select id={iid} required={it.required} value={String(row[it.name] ?? '')} onchange={(e) => (row[it.name] = e.currentTarget.value)}>
													{#if !it.required}<option value="">Not set</option>{/if}
													{#each it.options as o (o)}<option value={o}>{o}</option>{/each}
												</select>
											{:else if it.optionSource}
												<OptionSelect id={iid} value={String(row[it.name] ?? '')} load={loaderFor(it)} required={it.required} placeholder={it.examples[0] ?? ''} onchange={(v) => (row[it.name] = v)} />
											{:else}
												<input
													id={iid}
													type={it.kind === 'text' ? 'text' : 'number'}
													step={it.kind === 'integer' ? '1' : 'any'}
													autocomplete="off"
													value={String(row[it.name] ?? '')}
													oninput={(e) => (row[it.name] = e.currentTarget.value)}
													placeholder={it.examples[0] ?? ''}
													required={it.required}
													maxlength={it.maxLength}
													min={it.minimum}
													max={it.maximum}
												/>
											{/if}
											{#if it.description}<p class="field-note">{it.description}</p>{/if}
										{/if}
									</div>
								{/each}
								<button type="button" class="button" onclick={() => drafts[f.name].splice(i, 1)}>Remove<span class="sr-only"> {f.label} row {i + 1}</span></button>
							</div>
						{:else}
							<p class="field-note">No rows yet.</p>
						{/each}
						<div>
							<button type="button" class="button" onclick={() => (drafts[f.name] = [...(drafts[f.name] ?? []), emptyDraft(f.items ?? [])])}>Add row<span class="sr-only"> to {f.label}</span></button>
						</div>
					{/if}
					<div>
						<button type="button" class="button" aria-pressed={asJson[f.name] === true} onclick={() => toggleJson(f)}>
							{asJson[f.name] ? 'Back to rows' : 'View as JSON'}<span class="sr-only"> for {f.label}</span>
						</button>
					</div>
				</fieldset>
			{:else if f.kind === 'json'}
				<label for="{idPrefix}-{f.name}">{f.label} (JSON)</label>
				<textarea id="{idPrefix}-{f.name}" rows="4" autocomplete="off" bind:value={values[f.name] as string} required={f.required}></textarea>
			{:else if f.optionSource}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<OptionSelect
					id="{idPrefix}-{f.name}"
					value={String(values[f.name] ?? '')}
					load={loaderFor(f)}
					required={f.required}
					placeholder={f.examples[0] ?? ''}
					invalid={!!fieldProblem(f)}
					describedby="{idPrefix}-{f.name}-err"
					onchange={(v) => (values[f.name] = v)}
				/>
			{:else}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<input
					id="{idPrefix}-{f.name}"
					type={f.kind === 'text' ? 'text' : 'number'}
					step={f.kind === 'integer' ? '1' : 'any'}
					autocomplete="off"
					value={String(values[f.name] ?? '')}
					oninput={(e) => (values[f.name] = e.currentTarget.value)}
					placeholder={f.examples[0] ?? ''}
					aria-invalid={fieldProblem(f) ? true : undefined}
					aria-describedby="{idPrefix}-{f.name}-err"
					required={f.required}
					maxlength={f.maxLength}
					min={f.minimum}
					max={f.maximum}
				/>
			{/if}
			{#if f.description && f.kind !== 'object'}<p class="field-note" id="{idPrefix}-{f.name}-note">{f.description}</p>{/if}
			<p class="field-error" id="{idPrefix}-{f.name}-err" role={toggleProblem[f.name] || jsonProblem(f) ? 'alert' : undefined}>{fieldProblem(f) ?? ''}</p>
		</div>
	{/each}
	{#if problem}<p class="error" role="alert">{problem}</p>{/if}
	{@render children?.()}
	<div class="form-actions">
		<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : submitLabel}</button>
		{#if oncancel}<button type="button" class="button" disabled={busy} onclick={oncancel}>Cancel</button>{/if}
	</div>
</form>

<style>
	.schema-form {
		display: grid;
		gap: var(--space-m, 1rem);
		max-width: 30rem;
		min-width: 0;
		margin-top: var(--space-s, 0.5rem);
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label,
	.field .label {
		font-weight: var(--font-semibold);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.field-note,
	.readonly {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.field-error {
		margin: 0;
		color: var(--tone-red);
		font-size: 0.85rem;
	}

	.field-error:empty {
		display: none;
	}

	.rows {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}

	.rows legend {
		padding: 0;
		font-weight: var(--font-semibold);
	}

	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		padding: var(--space-s, 0.5rem);
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		min-width: 0;
	}

	.cell {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.sub {
		font-size: 0.9rem;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.form-actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}

	.schema-form :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
