<script lang="ts">
	import type { Project } from '$lib/api';
	import ModalDialog from '$lib/components/sessions/ModalDialog.svelte';
	import NewSessionForm from '$lib/components/NewSessionForm.svelte';

	/**
	 * New Session (IMM-2496): a modal that starts a session in any project the caller may start one in. The form
	 * is NewSessionForm.svelte, shared with the Sessions page's inline view (IMM-2594). Starting selects the new
	 * session and closes. The modal itself (focus trap, inert page, Escape, Done, tap outside) is ModalDialog.svelte,
	 * as for the stream filters.
	 */
	let {
		open = $bindable(false),
		opener,
		projects,
		organization = null,
		meID,
		onstarted
	}: {
		open: boolean;
		/** The control that opened it, which gets focus back on close. */
		opener?: HTMLElement | null;
		/** The projects the caller may start a session in. */
		projects: readonly Project[];
		/** The organization selected in the main menu, or null. */
		organization?: { id: string; name: string } | null;
		/** The signed-in user, who owns the unsent first message kept per project (IMM-2596). */
		meID?: string;
		/** A session was created: select it. */
		onstarted: (id: string, project: Project) => void;
	} = $props();
</script>

<ModalDialog bind:open {opener} title="New session" titleID="new-session-title" testid="new-session-backdrop">
	<NewSessionForm
		active={open}
		{projects}
		{organization}
		{meID}
		onstarted={(id, p) => {
			open = false;
			onstarted(id, p);
		}}
	/>
</ModalDialog>
