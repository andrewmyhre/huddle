<script lang="ts">
	import ModalDialog from './ModalDialog.svelte';

	/** Test only (IMM-3070): a ModalDialog with the default close button, open. */
	let open = $state(true);
</script>

<ModalDialog bind:open title="Plain" titleID="md-title" testid="md-backdrop"><p>body</p></ModalDialog>
