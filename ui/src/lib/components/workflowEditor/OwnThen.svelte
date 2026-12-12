<script lang="ts">
	import { UNTITLED, type Then, type ThenChoice } from './flow';
	import ThenControl from './ThenControl.svelte';

	/**
	 * IMM-3237: where a step's own (Any) output leads: its Any link, which the agent's Any answer, a missing or unknown
	 * answer, and the step with no named outcome all follow. Labelled "Then" with no named outcome, else "Any other
	 * answer". A target other than Next shows as a select; Next shows as a small "Then: Next" link that opens it, so an
	 * ordinary card stays quiet but End or a loop can always be picked (and picked again after Next). IMM-3238: drawn by
	 * ThenControl, as each outcome's route is.
	 */
	let {
		stepTitle,
		value,
		choices,
		named = false,
		readonly = false,
		route,
		onthen
	}: {
		stepTitle: string;
		/** The step's own target; unset is Next. */
		value?: Then;
		choices: ThenChoice[];
		/** Whether the step has a named outcome, so this is its "any other answer". */
		named?: boolean;
		readonly?: boolean;
		/** IMM-3238: its route key (branches.ts routeKey). */
		route?: string;
		onthen?: (then: Then) => void;
	} = $props();
</script>

<ThenControl label={named ? 'Any other answer' : 'Then'} name={stepTitle || UNTITLED} {value} {choices} {readonly} showLabel {route} testid="step-then" {onthen} />
