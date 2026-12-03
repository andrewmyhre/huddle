<script lang="ts">
	import type { DisplaySettings } from '$lib/api';
	import StreamFilters from '$lib/components/StreamFilters.svelte';
	import ModalDialog from './ModalDialog.svelte';

	/**
	 * The session log's show or hide switches in a modal (IMM-2490),
	 * opened by the filter glyph in the status row under the composer. The
	 * switches stay mounted while it is closed, so the user's settings are read
	 * when the session opens and apply before anyone opens the dialog, as
	 * they did when the switches sat above the stream. The modal itself (focus
	 * trap, inert page, Escape, Done, tap outside, focus back on the glyph) is
	 * `ModalDialog.svelte`.
	 */
	let {
		open = $bindable(false),
		display = $bindable(null),
		loadFailed = $bindable(false),
		opener
	}: {
		open: boolean;
		display: DisplaySettings | null;
		/** The settings could not be read: the glyph marks it (IMM-2490). */
		loadFailed?: boolean;
		/** The control that opened it, which gets focus back on close. */
		opener?: HTMLElement | null;
	} = $props();
</script>

<ModalDialog bind:open {opener} title="Filters" titleID="stream-filters-title" testid="filter-backdrop">
	<StreamFilters bind:display bind:loadFailed />
</ModalDialog>
