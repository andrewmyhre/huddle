<script lang="ts">
	import { onMount } from 'svelte';
	import { problemText, ApiError, organizationAccess } from '$lib/api';
	import { getOrgEmail, setOrgEmail, sendOrgEmailTest, type OrgEmail, type SetOrgEmailInput } from '$lib/api/orgEmail';
	import { getOrgContext } from '$lib/components/orgContext';

	/**
	 * An organization's email backend (IMM-2753, epic IMM-2752): AWS SES or
	 * SMTP, the sender address, and a test send to the signed-in person. For
	 * whoever holds OrganizationIntegrations: Patch (an Organization Admin or Owner,
	 * the same people as may rename the organization); /me only decides what
	 * to show, the API decides and a refusal is shown as it comes.
	 *
	 * Secrets are write-only: the page never receives one, only whether one is
	 * stored. A secret field left empty keeps the stored one, which the API
	 * allows only while what it is sent to is unchanged.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const allowed = $derived(organizationAccess(ctx.me).canRename(ctx.org.id));

	let loading = $state(true);
	let loadError: string | null = $state(null);
	let current = $state<OrgEmail | null>(null);

	let kind: 'ses' | 'smtp' = $state('ses');
	let enabled = $state(true);
	let senderAddress = $state('');
	let senderDomain = $state('');
	let addressTemplate = $state('');
	let region = $state('');
	let accessKeyId = $state('');
	let secretAccessKey = $state('');
	let host = $state('');
	let port = $state(587);
	let tls: 'starttls' | 'implicit' = $state('starttls');
	let username = $state('');
	let password = $state('');

	let busy = $state(false);
	let saved = $state(false);
	let actionError: string | null = $state(null);
	let testing = $state(false);
	let testResult: string | null = $state(null);
	let testError: string | null = $state(null);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const detail = problemText(e.problem);
			if (e.status === 403) return detail !== '' ? `You do not have permission to do that: ${detail}` : 'You do not have permission to do that.';
			if (detail !== '') return detail;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	function fill(c: OrgEmail) {
		current = c;
		if (!c.configured) return;
		kind = c.kind === 'smtp' ? 'smtp' : 'ses';
		enabled = c.enabled;
		senderAddress = c.sender_address ?? '';
		senderDomain = c.sender_domain ?? '';
		addressTemplate = c.address_template ?? '';
		region = c.ses?.region ?? '';
		accessKeyId = c.ses?.access_key_id ?? '';
		host = c.smtp?.host ?? '';
		port = c.smtp?.port ?? 587;
		tls = c.smtp?.tls ?? 'starttls';
		username = c.smtp?.username ?? '';
		// A secret is never filled in.
		secretAccessKey = '';
		password = '';
	}

	async function load() {
		loading = true;
		loadError = null;
		try {
			fill(await getOrgEmail(undefined, org.id));
		} catch (e) {
			loadError = describe(e);
		} finally {
			loading = false;
		}
	}

	onMount(() => {
		if (allowed) load();
		else loading = false;
	});

	function body(): SetOrgEmailInput {
		const b: SetOrgEmailInput = {
			kind,
			enabled,
			sender_address: senderAddress.trim(),
			sender_domain: senderDomain.trim() || undefined,
			address_template: senderDomain.trim() ? addressTemplate.trim() || undefined : undefined
		};
		if (kind === 'ses') {
			b.ses = { region: region.trim(), access_key_id: accessKeyId.trim(), secret_access_key: secretAccessKey || undefined };
		} else {
			b.smtp = { host: host.trim(), port: Number(port), tls, username: username || undefined, password: password || undefined };
		}
		return b;
	}

	async function save(e: Event) {
		e.preventDefault();
		busy = true;
		saved = false;
		actionError = null;
		testResult = testError = null;
		try {
			fill(await setOrgEmail(undefined, org.id, body()));
			saved = true;
		} catch (err) {
			actionError = describe(err);
		} finally {
			busy = false;
		}
	}

	async function test() {
		testing = true;
		testResult = testError = null;
		try {
			const r = await sendOrgEmailTest(undefined, org.id);
			testResult = `Sent to ${r.sent_to}. Check your inbox.`;
		} catch (err) {
			testError = describe(err);
		} finally {
			testing = false;
		}
	}

	// Whether a stored secret would be kept if the field is left empty: the
	// API keeps it only while what it is sent to is unchanged (the SES access
	// key id; the SMTP host, port and username), so editing one of those
	// removes the "Stored" promise and makes the field required.
	const hasSecret = $derived(
		kind === 'ses'
			? current?.kind === 'ses' && !!current.ses?.has_secret && accessKeyId.trim() === current.ses.access_key_id
			: current?.kind === 'smtp' &&
					!!current.smtp?.has_password &&
					host.trim() === current.smtp.host &&
					Number(port) === current.smtp.port &&
					username === (current.smtp.username ?? '')
	);
</script>

{#if !allowed}
	<p role="alert">Changing an organization's email settings needs an Organization Admin or Owner.</p>
{:else if loading}
	<p role="status">Loading email settings…</p>
{:else if loadError}
	<p class="error" role="alert">{loadError}</p>
{:else}
	<section class="email" aria-labelledby="email-h">
		<h2 id="email-h">Email</h2>
		<p class="field-note">
			The backend {org.name}'s agents send mail through. Passwords and keys are write-only: once saved they are never shown again, and
			leaving one empty keeps the stored one while the host, port, username or access key stay the same.
		</p>
		{#if current && !current.configured}
			<p class="empty">No email backend is set up yet.</p>
		{/if}
		<form onsubmit={save}>
			<div class="field">
				<label for="email-kind">Backend</label>
				<select id="email-kind" value={kind} onchange={(e) => (kind = e.currentTarget.value === 'smtp' ? 'smtp' : 'ses')}>
					<option value="ses">AWS SES</option>
					<option value="smtp">SMTP</option>
				</select>
			</div>
			<div class="field">
				<label for="email-sender">Sender address</label>
				<input id="email-sender" type="text" inputmode="email" autocomplete="off" bind:value={senderAddress} placeholder="agents@example.com" required />
			</div>
			<div class="field">
				<label for="email-domain">Sender domain (optional)</label>
				<input id="email-domain" type="text" autocomplete="off" bind:value={senderDomain} placeholder="mail.example.com" />
				<p class="field-note">A domain you control, so a project's mail can come from its own address at it.</p>
			</div>
			{#if senderDomain.trim()}
				<div class="field">
					<label for="email-template">Address template</label>
					<input id="email-template" type="text" autocomplete="off" bind:value={addressTemplate} placeholder={'{project}.{org}'} />
					<p class="field-note">The part before the @, using {'{project}'} and {'{org}'}.</p>
				</div>
			{/if}

			{#if kind === 'ses'}
				<div class="field">
					<label for="email-region">AWS region</label>
					<input id="email-region" type="text" autocomplete="off" bind:value={region} placeholder="us-east-1" required />
				</div>
				<div class="field">
					<label for="email-akid">Access key id</label>
					<input id="email-akid" type="text" autocomplete="off" bind:value={accessKeyId} required />
				</div>
				<div class="field">
					<label for="email-secret">Secret access key</label>
					<input
						id="email-secret"
						type="password"
						autocomplete="new-password"
						bind:value={secretAccessKey}
						placeholder={hasSecret ? 'Stored. Leave empty to keep it.' : ''}
						required={!hasSecret}
					/>
				</div>
			{:else}
				<div class="field">
					<label for="email-host">SMTP host</label>
					<input id="email-host" type="text" autocomplete="off" bind:value={host} placeholder="smtp.example.com" required />
				</div>
				<div class="field">
					<label for="email-port">Port</label>
					<input id="email-port" type="number" min="1" max="65535" bind:value={port} required />
				</div>
				<div class="field">
					<label for="email-tls">Encryption</label>
					<select id="email-tls" value={tls} onchange={(e) => (tls = e.currentTarget.value === 'implicit' ? 'implicit' : 'starttls')}>
						<option value="starttls">STARTTLS (usually port 587)</option>
						<option value="implicit">TLS from the start (usually port 465)</option>
					</select>
				</div>
				<div class="field">
					<label for="email-user">Username (optional)</label>
					<input id="email-user" type="text" autocomplete="off" bind:value={username} />
				</div>
				{#if username}
					<div class="field">
						<label for="email-pass">Password</label>
						<input
							id="email-pass"
							type="password"
							autocomplete="new-password"
							bind:value={password}
							placeholder={hasSecret ? 'Stored. Leave empty to keep it.' : ''}
							required={!hasSecret}
						/>
					</div>
				{/if}
			{/if}

			<label class="check"><input type="checkbox" bind:checked={enabled} /> Agents may send mail through this backend</label>

			<div class="actions">
				<button type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save'}</button>
				{#if current?.configured}
					<button type="button" onclick={test} disabled={testing || busy}>{testing ? 'Sending…' : 'Send test email to me'}</button>
				{/if}
			</div>
			{#if saved}<p class="notice" role="status">Saved.</p>{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
			{#if testResult}<p class="notice" role="status">{testResult}</p>{/if}
			{#if testError}<p class="error" role="alert">{testError}</p>{/if}
			{#if current?.configured}
				<p class="field-note">The test goes to your own address only, through the settings last saved.</p>
			{/if}
		</form>
	</section>
{/if}

<style>
	form {
		display: grid;
		gap: var(--space-m);
		max-width: 30rem;
		min-width: 0;
	}

	.check {
		min-height: 44px;
		display: flex;
		gap: var(--space-s);
		align-items: center;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s);
	}

	.actions button {
		min-height: 44px;
	}
</style>
