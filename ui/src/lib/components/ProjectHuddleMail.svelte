<script lang="ts">
	import { onMount } from 'svelte';
	import { ApiError, problemText } from '$lib/api';
	import { getHuddleMail, setHuddleMail, type ProjectHuddleMail } from '$lib/api/huddleMail';

	/**
	 * A project's Huddle Mail opt-in (IMM-2755, epic IMM-2752): one row on the
	 * MCP tab with a switch, off until a Project Manager turns it on. Every
	 * member sees whether it is on; the switch shows only with `canManage`
	 * (ProjectMCPServers: Patch), and the API still decides.
	 *
	 * It cannot be turned on while the project's organization has no email
	 * backend, or has one that is switched off: the row says which, and links to
	 * the organization's Email tab when `orgEmailHref` is given (the caller may
	 * manage the organization). Turning it off is always possible.
	 */
	let {
		projectID,
		canManage = false,
		orgEmailHref = null
	}: {
		projectID: string;
		canManage?: boolean;
		// The organization's Email tab, for a caller who may manage the organization.
		orgEmailHref?: string | null;
	} = $props();

	let mail = $state<ProjectHuddleMail | null>(null);
	let loading = $state(true);
	let busy = $state(false);
	let error: string | null = $state(null);
	let notice: string | null = $state(null);

	const blocked = $derived(mail !== null && mail.backend !== 'ready');
	// The switch cannot turn it on while blocked; it can always turn it off.
	const locked = $derived(busy || (blocked && mail !== null && !mail.enabled));
	const reason = $derived(
		mail === null || mail.backend === 'ready'
			? null
			: mail.backend === 'none'
				? 'This organization has no email backend, so Huddle Mail cannot be turned on.'
				: 'This organization’s email backend is switched off, so Huddle Mail cannot be turned on.'
	);

	onMount(async () => {
		try {
			mail = await getHuddleMail(undefined, projectID);
		} catch (e) {
			error =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s Huddle Mail setting.'
					: 'Could not load the Huddle Mail setting. Please try again.';
		} finally {
			loading = false;
		}
	});

	async function toggle(next: boolean, box: HTMLInputElement) {
		busy = true;
		error = null;
		notice = null;
		try {
			mail = await setHuddleMail(undefined, projectID, next);
			notice = next
				? 'Huddle Mail is on. Sessions started from now on get it; restart a running session to give it the tools.'
				: 'Huddle Mail is off. A session already running is refused its next call.';
		} catch (e) {
			// The switch goes back to what the server has.
			box.checked = mail?.enabled ?? false;
			if (e instanceof ApiError && e.status === 403) {
				error = 'You do not have permission to change this project’s MCP servers.';
			} else {
				const text = e instanceof ApiError ? problemText(e.problem) : '';
				error = text !== '' ? text : 'Could not change Huddle Mail. Please try again.';
			}
		} finally {
			busy = false;
		}
	}
</script>

<section class="mail" aria-labelledby="huddle-mail-heading">
	<div class="head">
		<h3 id="huddle-mail-heading">Huddle Mail</h3>
		<span class="chip">Built-in</span>
		{#if mail}
			{#if canManage}
				<label class="switch">
					<input
						type="checkbox"
						role="switch"
						checked={mail.enabled}
						disabled={locked}
						aria-describedby={reason ? 'huddle-mail-reason' : 'huddle-mail-about'}
						onchange={(e) => toggle(e.currentTarget.checked, e.currentTarget)}
					/>
					<span>{mail.enabled ? 'On' : 'Off'}<span class="sr-only"> for this project</span></span>
				</label>
			{:else}
				<span class="chip" data-testid="huddle-mail-state">{mail.enabled ? 'On' : 'Off'}</span>
			{/if}
		{/if}
	</div>
	<p class="about" id="huddle-mail-about">
		Lets agents email Huddle users. Only Huddle users can receive mail, every send needs approval, and mail is sent from the
		organization’s email backend.
	</p>
	{#if loading}
		<p role="status">Loading Huddle Mail…</p>
	{/if}
	{#if reason && mail && !mail.enabled}
		<p class="reason" id="huddle-mail-reason">
			{reason}
			{#if orgEmailHref}<a class="link" href={orgEmailHref}>Open the organization’s Email settings</a>{:else}An organization administrator
				can set it up in the organization’s Email settings.{/if}
		</p>
	{:else if reason && mail}
		<p class="reason" id="huddle-mail-reason">
			Its organization’s email backend is {mail.backend === 'none' ? 'gone' : 'switched off'}, so sends are refused until it is
			restored.
			{#if orgEmailHref}<a class="link" href={orgEmailHref}>Open the organization’s Email settings</a>{/if}
		</p>
	{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}
</section>

<style>
	.mail {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
	}

	.head {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	h3 {
		margin: 0;
		font-size: 1rem;
	}

	.chip {
		padding: 0.1rem 0.5rem;
		border: 1px solid currentColor;
		border-radius: 999px;
		font-size: 0.85rem;
		color: var(--ink-dim);
		white-space: nowrap;
	}

	.switch {
		display: inline-flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
		min-width: 44px;
	}

	.switch input {
		width: 24px;
		height: 24px;
		margin: 10px;
	}

	.about,
	.reason {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.9rem;
		overflow-wrap: anywhere;
	}

	.reason {
		color: var(--ink);
	}

	.link {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}
</style>
