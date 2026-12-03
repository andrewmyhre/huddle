<script lang="ts">
	import { getProjectInstructions, setProjectInstructions } from '$lib/api';
	import InstructionsEditor from './InstructionsEditor.svelte';

	/**
	 * The Instructions section of a project's settings (IMM-2566). Shown with
	 * the other self-saving sections, to those who may patch the project
	 * (Projects: Patch).
	 */
	let { projectID }: { projectID: string } = $props();
</script>

<InstructionsEditor
	load={() => getProjectInstructions(undefined, projectID)}
	save={(body) => setProjectInstructions(undefined, projectID, body)}
	lede="Given to the agent of every new session in this project, in its system prompt, like a CLAUDE.md, after the organization's instructions. They are kept here, not in the project's files, so nobody who can write files can change them. A change applies from a session's next start or resume; a running agent keeps what it started with."
/>
