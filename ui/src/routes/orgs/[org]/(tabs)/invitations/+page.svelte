<script lang="ts">
	import { tick } from 'svelte';
	import {
		listOrganizationInvitations,
		inviteToOrganization,
		revokeInvitation,
		resendInvitation,
		organizationAccess,
		grantableOrganizationRoles,
		problemText,
		ApiError,
		PROJECT_ROLES,
		type Organization,
		type Invitation
	} from '$lib/api';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { getOrgContext } from '$lib/components/orgContext';
	import PersonalMembersNote from '$lib/components/PersonalMembersNote.svelte';

	/**
	 * The Invitations tab (IMM-2250, IMM-2365): for whoever holds
	 * RoleBindings: Read there, the pending invitations, with invite and
	 * revoke. Each failure sits beside what failed, focused, like the bind
	 * form's.
	 */

	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const projects = $derived(ctx.projects);
	const allowed = $derived(organizationAccess(ctx.me).canManageBindings(ctx.org.id));

	let invitations: Invitation[] = $state([]);
	let invitationsError: string | null = $state(null);
	let inviteEmail = $state('');
	let inviteRole = $state<string>(PROJECT_ROLES[0]);
	let inviteWhere = $state('');
	let inviteError: string | null = $state(null);
	let inviteErrorEl: HTMLElement | undefined = $state();
	let inviteNotice: string | null = $state(null);
	let revokeError: string | null = $state(null);
	let revokeErrorEl: HTMLElement | undefined = $state();
	let busy = $state(false);
	$effect(() => userDirectory.want(invitations.map((i) => i.invited_by)));

	// A personal organization has no members besides its owner, so an invitation there names a project
	// (the server refuses one that does not: IMM-2734).
	const personal = $derived(org.personal === true);
	const where = $derived(inviteWhere !== '' || !personal ? inviteWhere : (projects[0]?.id ?? ''));
	const inviteRoleChoices = $derived<readonly string[]>(
		where === '' ? [...PROJECT_ROLES, ...grantableOrganizationRoles(ctx.me, org.id)] : PROJECT_ROLES
	);

	// The role shown and sent: `inviteRole`, unless the choices here do not offer it.
	const shownRole = $derived(inviteRoleChoices.includes(inviteRole) ? inviteRole : inviteRoleChoices[0]);

	// Only the shape: something@something. The server decides what is valid.
	const EMAIL_SHAPE = /^[^\s@]+@[^\s@]+$/;

	function describeInvite(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 409) return 'That email already has a pending invitation to this role here. Revoke it first to change it.';
			if (e.status === 403) return text ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			if (e.status === 422) return text ? `The server did not accept that invitation: ${text}` : 'The server did not accept that invitation.';
			return text || `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	/** What the invitations tab says about an invitation's email (IMM-2690); null says nothing. */
	function emailStatusText(status: Invitation['email_status']): string | null {
		switch (status) {
			case 'sent':
				return 'Email sent.';
			case 'failed':
				return 'The email could not be sent.';
			case 'not_configured':
				return 'Email not configured.';
			default:
				return null;
		}
	}

	function projectLabel(id: string | null): string {
		if (id === null) return 'Whole organization';
		return projects.find((p) => p.id === id)?.slug ?? id;
	}

	async function loadInvitations(o: Organization) {
		invitationsError = null;
		try {
			invitations = await listOrganizationInvitations(undefined, o.id);
		} catch (e) {
			invitations = [];
			invitationsError = describeInvite(e);
		}
	}

	// Never asked for without RoleBindings: Read.
	$effect(() => {
		if (allowed) loadInvitations(org);
	});

	function expiry(iso: string): string {
		return new Date(iso).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
	}

	function changeInviteWhere(v: string) {
		inviteWhere = v;
		// The choices follow `where`, which has not re-derived yet in this tick.
		const choices: readonly string[] = v === '' ? [...PROJECT_ROLES, ...grantableOrganizationRoles(ctx.me, org.id)] : PROJECT_ROLES;
		if (!choices.includes(inviteRole)) inviteRole = choices[0];
	}

	async function invite(e: SubmitEvent, o: Organization) {
		e.preventDefault();
		inviteError = null;
		inviteNotice = null;
		revokeError = null;
		const email = inviteEmail.trim();
		if (!EMAIL_SHAPE.test(email)) {
			inviteError = 'Enter an email address such as person@example.com.';
			await tick();
			inviteErrorEl?.focus();
			return;
		}
		busy = true;
		try {
			const made = await inviteToOrganization(undefined, o.id, {
				email,
				role: shownRole,
				...(where ? { project: where } : {})
			});
			inviteEmail = '';
			const what = `Invited ${made.email} as ${made.role} ${made.project_id ? `in project ${projectLabel(made.project_id)}` : 'in the whole organization'}.`;
			const how =
				made.email_status === 'sent'
					? `We emailed them. They sign in with Google using exactly ${made.email}.`
					: made.email_status === 'failed'
						? `The email could not be sent, so tell them yourself (or use Resend below): they sign in with Google using exactly ${made.email}.`
						: `Email is not configured, so nothing was sent: tell them to sign in with Google using exactly ${made.email}.`;
			inviteNotice = `${what} ${how} The organization appears after their next sign-in.`;
			await loadInvitations(o);
		} catch (err) {
			inviteError = describeInvite(err);
			await tick();
			inviteErrorEl?.focus();
		} finally {
			busy = false;
		}
	}

	async function resend(o: Organization, i: Invitation) {
		busy = true;
		revokeError = null;
		inviteError = null;
		inviteNotice = null;
		try {
			await resendInvitation(undefined, o.id, i.id);
			await loadInvitations(o);
		} catch (err) {
			revokeError =
				err instanceof ApiError && err.status === 429
					? 'That invitation was emailed a moment ago. Wait a minute before sending it again.'
					: describeInvite(err);
			await tick();
			revokeErrorEl?.focus();
		} finally {
			busy = false;
		}
	}

	async function revoke(o: Organization, i: Invitation) {
		busy = true;
		revokeError = null;
		inviteError = null;
		inviteNotice = null;
		try {
			await revokeInvitation(undefined, o.id, i.id);
			await loadInvitations(o);
		} catch (err) {
			revokeError = describeInvite(err);
			await tick();
			revokeErrorEl?.focus();
		} finally {
			busy = false;
		}
	}
</script>

{#if allowed}
	<section aria-labelledby="org-invitations">
		<h2 id="org-invitations">Invitations</h2>
		<p class="lede">
			Invite someone who has not signed in yet by their email. We email them, and they sign in with Google using exactly that address, and the organization appears after their next sign-in. An invitation expires after 14 days.
		</p>
		{#if revokeError}
			<p class="error" role="alert" tabindex="-1" bind:this={revokeErrorEl}>{revokeError}</p>
		{/if}
		{#if invitationsError}
			<p class="error" role="alert">{invitationsError}</p>
		{:else if invitations.length === 0}
			<p class="empty">No pending invitations.</p>
		{:else}
			<ul class="rows" aria-label="Pending invitations">
				{#each invitations as i (i.id)}
					<li class="row">
						<span class="main">
							<span class="name">{i.email}</span>
							<span class="person">{i.role}</span>
							<span class="meta">
								{projectLabel(i.project_id ?? null)}. Invited by {userDirectory.label(i.invited_by)}. Expires {expiry(i.expires_at)}.
							</span>
							{#if emailStatusText(i.email_status)}
								<span class="meta email-status">{emailStatusText(i.email_status)}</span>
							{/if}
						</span>
{#if i.email_status !== 'not_configured'}
						<button
							type="button"
							class="button"
							aria-label="Resend the email of the invitation of {i.email} as {i.role} in {projectLabel(i.project_id ?? null)}"
							onclick={() => resend(org, i)}
							disabled={busy}
						>
							Resend
						</button>
{/if}
						<button
							type="button"
							class="button danger"
							aria-label="Revoke the invitation of {i.email} as {i.role} in {projectLabel(i.project_id ?? null)}"
							onclick={() => revoke(org, i)}
							disabled={busy}
						>
							Revoke
						</button>
					</li>
				{/each}
			</ul>
		{/if}

		{#if personal}<PersonalMembersNote />{/if}
		<form class="bind" onsubmit={(e) => invite(e, org)} aria-label="Invite by email" novalidate>
			<div class="field">
				<label for="invite-email">Email</label>
				<input id="invite-email" type="text" inputmode="email" bind:value={inviteEmail} autocomplete="off" autocapitalize="off" spellcheck="false" disabled={busy} />
				<p class="field-note">The Google account's email address.</p>
			</div>
			<div class="field">
				<label for="invite-where">Where</label>
				<select id="invite-where" value={where} onchange={(e) => changeInviteWhere(e.currentTarget.value)} disabled={busy}>
					{#if !personal}<option value="">Whole organization</option>{/if}
					{#each projects as p (p.id)}
						<option value={p.id}>{p.slug}</option>
					{/each}
				</select>
			</div>
			<div class="field">
				<label for="invite-role">Role</label>
				<select id="invite-role" value={shownRole} onchange={(e) => (inviteRole = e.currentTarget.value)} disabled={busy}>
					{#each inviteRoleChoices as r (r)}
						<option value={r}>{r}</option>
					{/each}
				</select>
			</div>
			{#if inviteError}
				<p class="error" role="alert" tabindex="-1" bind:this={inviteErrorEl}>{inviteError}</p>
			{/if}
			{#if inviteNotice}
				<p class="notice" role="status">{inviteNotice}</p>
			{/if}
			<div>
				<button type="submit" class="button primary" disabled={busy || (personal && where === '')}>{busy ? 'Saving…' : 'Invite'}</button>
			</div>
		</form>
	</section>
{:else}
	<p class="error" role="alert">You do not have permission to view invitations in this organization.</p>
{/if}
