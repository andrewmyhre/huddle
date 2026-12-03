<script lang="ts">
	// Test harness for MessageEditor (IMM-2950): binds `value` the way Composer does and shows it, so a test reads the markdown the page would send.
	import { untrack } from 'svelte';
	import MessageEditor from './MessageEditor.svelte';
	let {
		initial = '',
		disabled = false,
		placeholder,
		inline = false,
		onkeydown,
		onpaste,
		onselection,
		aria = {}
	}: {
		initial?: string;
		disabled?: boolean;
		placeholder?: string;
		inline?: boolean;
		onkeydown?: (e: KeyboardEvent) => void;
		onpaste?: (e: ClipboardEvent) => void;
		onselection?: (before: string) => void;
		aria?: Record<string, string | boolean | undefined>;
	} = $props();
	let value = $state(untrackedInitial());
	function untrackedInitial() {
		return initial;
	}
	let ed: MessageEditor | undefined = $state();
	export function replaceBeforeCaret(n: number, t: string) {
		return ed!.replaceBeforeCaret(n, t);
	}
	export function write(v: string) {
		value = v;
	}
	let typed = $state(0);
	// Counting inside an effect must not subscribe to the count (an update during setEditable would loop).
	const count = () => untrack(() => typed++);
</script>

<MessageEditor bind:this={ed} bind:value id="h" label="Msg" {disabled} {placeholder} {inline} {onkeydown} {onpaste} {onselection} {aria} oninput={count} />
<output data-testid="out" data-value={value} data-typed={typed}></output>
