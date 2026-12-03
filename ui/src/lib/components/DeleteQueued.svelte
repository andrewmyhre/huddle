<script lang="ts">
	import { ApiError, deleteSession, deleteSessions, problemText } from '$lib/api';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';

	/**
	 * "Delete queued" for one project in the sessions pane (IMM-2449, IMM-2947). The
	 * pane's own rows are cut by its filters and its page size, so the number
	 * the confirmation names comes from the server: a dry run of the delete
	 * (the same filter and permission as the delete itself) answers how many
	 * of the project's sessions are queued. The confirmation names
	 * min(matched, 100) ("the oldest 100 of 140" past the bound), and the
	 * delete is sent with that as its limit, so one queued after the
	 * confirmation is not deleted too. The answer is said in a status line:
	 * sessions left in place, and any this call stopped but could not
	 * delete in time (now stopped, so a retry by status would not find them),
	 * which get a button that deletes them by id. `ondone` lets the page read
	 * the listing again.
	 */
	let {
		projectID,
		projectName,
		ondone
	}: {
		projectID: string;
		projectName: string;
		ondone?: () => void;
	} = $props();

	const BOUND = 100;

	let busy = $state(false);
	let trigger: HTMLButtonElement | undefined = $state();
	// What the dry run found: the number to delete and how many matched.
	let confirming: { n: number; matched: number } | null = $state(null);
	let result: string | null = $state(null);
	let failure: string | null = $state(null);
	// Sessions a delete stopped but did not delete, by id.
	let stranded: string[] = $state([]);

	const plural = (n: number, what = 'queued session') => `${n} ${what}${n === 1 ? '' : 's'}`;

	function problem(e: unknown, fallback: string): string {
		return e instanceof ApiError && e.status === 403
			? 'You do not have permission to delete sessions in this project.'
			: (e instanceof ApiError && problemText(e.problem)) || fallback;
	}

	async function ask() {
		busy = true;
		failure = null;
		result = null;
		try {
			const dry = await deleteSessions(undefined, projectID, ['queued'], { dryRun: true, limit: BOUND });
			if (dry.matched === 0) result = `No sessions are queued in ${projectName} now.`;
			else confirming = { n: Math.min(dry.matched, BOUND), matched: dry.matched };
		} catch (e) {
			failure = problem(e, 'Could not count the queued sessions. Please try again.');
		} finally {
			busy = false;
		}
	}

	async function confirm() {
		if (!confirming) return;
		const { n } = confirming;
		busy = true;
		failure = null;
		result = null;
		try {
			const out = await deleteSessions(undefined, projectID, ['queued'], { limit: n });
			const parts = [`Deleted ${plural(out.deleted)}.`];
			const stopped = out.stopped_ids ?? [];
			const left = out.skipped - stopped.length;
			if (left > 0)
				parts.push(
					`${left} could not be deleted yet (in flight on another server, a harness still shutting down, or busy starting); try again shortly.`
				);
			if (stopped.length > 0)
				parts.push(`${plural(stopped.length, 'session')} stopped but not deleted in time; they are now stopped.`);
			if (out.has_more) parts.push('More are queued: delete again for the rest.');
			stranded = stopped;
			result = parts.join(' ');
			ondone?.();
		} catch (e) {
			failure = problem(e, 'Could not delete the queued sessions. Please try again.');
		} finally {
			confirming = null;
			busy = false;
		}
	}

	async function deleteStranded() {
		busy = true;
		failure = null;
		const kept: string[] = [];
		let deleted = 0;
		for (const id of stranded) {
			try {
				await deleteSession(undefined, projectID, id);
				deleted++;
			} catch (e) {
				if (e instanceof ApiError && e.status === 404) continue;
				kept.push(id);
				failure = problem(e, 'Could not delete a stopped session. Please try again.');
			}
		}
		stranded = kept;
		result = `Deleted ${plural(deleted, 'stopped session')}.`;
		busy = false;
		ondone?.();
	}
</script>

<span class="delete-queued">
	<button bind:this={trigger} type="button" class="button danger small" onclick={ask} disabled={busy} aria-expanded={confirming !== null}>
		Delete queued
	</button>
	{#if confirming}
		<ConfirmDialog
			title="Delete queued sessions?"
			confirmLabel="Delete {plural(confirming.n)}"
			busyLabel="Deleting…"
			{busy}
			restoreFocus={() => trigger}
			oncancel={() => (confirming = null)}
			onconfirm={confirm}
		>
			<p>
				Delete {confirming.matched > confirming.n
					? `the oldest ${confirming.n} of ${confirming.matched} queued sessions`
					: plural(confirming.n)} in {projectName}? Their messages and events are deleted for good.
			</p>
		</ConfirmDialog>
	{/if}
	{#if result}<span class="note" role="status">{result}</span>{/if}
	{#if stranded.length > 0}
		<button type="button" class="button danger small" onclick={deleteStranded} disabled={busy}>
			Delete the {plural(stranded.length, 'stopped session')}
		</button>
	{/if}
	{#if failure}<span class="error" role="alert">{failure}</span>{/if}
</span>

<style>
	.delete-queued {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		font-size: 0.875rem;
		font-weight: normal;
	}

	.small {
		padding: 0.15rem 0.5rem;
		font-size: 0.8125rem;
	}
</style>
