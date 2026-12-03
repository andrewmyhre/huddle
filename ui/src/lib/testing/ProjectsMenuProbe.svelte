<script lang="ts">
	import type { Snippet } from 'svelte';
	import ProjectsMenuPane from '$lib/components/ProjectsMenuPane.svelte';

	// A page's stand-in that mounts the project pages' menu (IMM-2941), as a layout for PaneOutlet (which passes `children`).
	let { children: _children }: { children?: Snippet } = $props();
</script>

<ProjectsMenuPane />
