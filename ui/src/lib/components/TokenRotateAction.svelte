<script lang="ts">
	import type { InstallToken, OrganizationToken, ProjectToken } from '$lib/api';

	/**
	 * The Rotate button beside Revoke on a live token (IMM-2842), given to
	 * ProjectTokens through its `rowActions` snippet on all three pages. It
	 * asks ProjectTokens to open the confirm; nothing is sent from here. It is
	 * hidden for a token already rotated (a token is rotated once: its
	 * replacement is the one to rotate) and for a revoked one, which the list
	 * does not offer actions for at all. It sits wherever Revoke does, so it
	 * is shown to exactly the people the page already lets manage tokens.
	 */
	let {
		token,
		rotate,
		busy = false
	}: {
		token: ProjectToken | OrganizationToken | InstallToken;
		rotate: (t: ProjectToken | OrganizationToken | InstallToken) => void;
		busy?: boolean;
	} = $props();
</script>

{#if token.status !== 'revoked' && token.rotated_at === null}
	<button type="button" class="button" onclick={() => rotate(token)} disabled={busy}>Rotate</button>
{/if}
