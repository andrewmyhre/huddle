import { render } from '@testing-library/svelte';
import type { Component } from 'svelte';
import type { Invitation, Me, Organization, Project, RoleBinding } from '$lib/api';
import { ORG_CONTEXT_KEY } from '$lib/components/orgContext';

/** Fixtures shared by the organization tab tests (IMM-2365). */

export const acme: Organization = {
	id: '00000000-0000-4000-8000-000000000002',
	name: 'Acme',
	slug: 'acme',
	created_by: 'u-1',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};
export const other: Organization = { ...acme, id: '00000000-0000-4000-8000-000000000003', name: 'Other', slug: 'other' };

export const research: Project = {
	id: '44444444-4444-4444-8444-444444444444',
	name: 'Research',
	slug: 'research',
	organization_id: acme.id,
	organization_slug: 'acme',
	allowed_providers: null,
	created_by: 'u-1',
	default: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

export const pending: Invitation = {
	id: '55555555-5555-4555-8555-555555555555',
	email: 'new@example.com',
	role: 'Contributor',
	project_id: research.id,
	invited_by: 'u-1',
	created_at: '2026-01-01T12:00:00Z',
	expires_at: '2026-01-15T12:00:00Z',
	email_status: 'sent',
	email_attempted_at: '2026-01-01T12:00:00Z'
};

export const user = (roles: Me['roles'], multiple_organizations = true): Me => ({
	id: 'u-1',
	name: 'Robin Vale',
	email: '',
	avatar: '',
	roles,
	multiple_organizations
});
export const acmeAdmin = user([{ role: 'Organization Admin', domain: `org:${acme.id}` }]);
export const acmeOwner = user([{ role: 'Organization Owner', domain: `org:${acme.id}` }]);
export const providerManager = user([{ role: 'Provider Manager', domain: `org:${acme.id}` }]);
export const contributor = user([{ role: 'Contributor', domain: research.id }]);

export const adminBinding: RoleBinding = { subject: 'u-1', role: 'Organization Admin', project_id: null };
export const contribBinding: RoleBinding = { subject: 'u-2', role: 'Contributor', project_id: research.id };

/** Mount one tab page the way the organization layout does: with the org context above it. */
export function renderTab(
	Page: Component<Record<string, never>>,
	{ me = acmeAdmin as Me | null, org = acme, projects = [research], multiOrg = true } = {}
) {
	return render(Page, { context: new Map([[ORG_CONTEXT_KEY, { org, me, projects, multiOrg }]]) });
}
