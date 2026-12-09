<script lang="ts">
	import type { WorkflowStep } from '$lib/api/workflowSteps';
	import { END } from '$lib/workflowLinkPlan';

	/**
	 * The next steps of one output (IMM-3169): a checkbox per step, so an output can run several in parallel (ADR 0005
	 * 4.2), and "Ends the run", which excludes the others (an output either ends or goes somewhere). Nothing checked
	 * means no link: `noLink` says what the output then does. A native fieldset of checkboxes, so it works by keyboard
	 * and at 390px; at most 10 may be checked, as the server allows.
	 */
	let { steps, value = $bindable([]), disabled = false, noLink, legend = 'Next steps' }: { steps: Pick<WorkflowStep, 'id' | 'name'>[]; value?: string[]; disabled?: boolean; noLink: string; legend?: string } = $props();
	const MAX = 10;
	const picked = (id: string) => value.includes(id);
	function toggle(id: string, on: boolean) {
		if (id === END) value = on ? [END] : [];
		else value = on ? [...value.filter((v) => v !== END), id] : value.filter((v) => v !== id);
	}
	const full = $derived(value.filter((v) => v !== END).length >= MAX);
</script>

<fieldset class="targets">
	<legend>{legend}</legend>
	{#each steps as t (t.id)}
		<label class="check"><input type="checkbox" checked={picked(t.id)} disabled={disabled || (full && !picked(t.id))} onchange={(e) => toggle(t.id, e.currentTarget.checked)} />{t.name}</label>
	{/each}
	<label class="check"><input type="checkbox" checked={picked(END)} {disabled} onchange={(e) => toggle(END, e.currentTarget.checked)} />Ends the run</label>
	<p class="note" aria-live="polite">{value.length === 0 ? noLink : value.length > 1 ? 'These steps run in parallel.' : ''}</p>
</fieldset>

<style>
	.targets {
		display: grid;
		gap: 2px;
		margin: 0;
		padding: 0;
		border: 0;
		max-height: 14rem;
		overflow: auto;
	}
	.check {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
	}
	.note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
	}
	.note:empty {
		display: none;
	}
</style>
