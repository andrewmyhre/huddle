<script lang="ts" module>
	import type { PermissionMode } from '$lib/api';

	/** IMM-3236: the modes' names, as the session's permission mode control and the default's select say them. */
	export const RUN_MODE_NAMES: Record<PermissionMode, string> = { ask: 'Ask', accept_edits: 'Auto-accept edits', auto: 'Auto' };
</script>

<script lang="ts">
	/**
	 * IMM-3236: a run's permission mode, as a small chip, when it is more than Ask: Auto-accept edits or Auto. A run's
	 * read gives `permission_mode` null for inherit and not the mode that gives, so null (and Ask) shows nothing.
	 */
	let { mode }: { mode: PermissionMode | null | undefined } = $props();
</script>

{#if mode === 'auto' || mode === 'accept_edits'}
	<span class="chip" class:auto={mode === 'auto'} data-testid="run-mode-chip" data-mode={mode} title="Permission mode: {RUN_MODE_NAMES[mode]}"
		><span class="visually-hidden">{'Permission mode: '}</span>{RUN_MODE_NAMES[mode]}</span
	>
{/if}

<style>
	.chip {
		display: inline-flex;
		align-items: center;
		padding: 0 0.5rem;
		border: 1px solid var(--tone-amber);
		border-radius: 999px;
		color: var(--tone-amber);
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		line-height: 1.5;
		white-space: nowrap;
	}

	.chip.auto {
		background: color-mix(in srgb, var(--tone-amber) 12%, transparent);
	}
</style>
