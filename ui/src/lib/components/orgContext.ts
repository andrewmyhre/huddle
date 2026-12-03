import { getContext, setContext } from 'svelte';
import type { Me, Organization, Project } from '$lib/api';

/**
 * What the organization layout (routes/orgs/[org]/(tabs)/+layout.svelte)
 * hands the tab pages under it: the organization, the caller and the
 * organization's projects, loaded once for all tabs (IMM-2365). Properties
 * are read lazily, so a page sees a reload.
 */
export type OrgContext = {
	readonly org: Organization;
	readonly me: Me | null;
	readonly multiOrg: boolean;
	readonly projects: Project[];
};

const KEY = Symbol('org-context');

export function setOrgContext(ctx: OrgContext): void {
	setContext(KEY, ctx);
}

export function getOrgContext(): OrgContext {
	const ctx = getContext<OrgContext | undefined>(KEY);
	if (!ctx) throw new Error('getOrgContext: no organization layout above this page');
	return ctx;
}

/** The context key, for tests that mount a tab page alone. */
export const ORG_CONTEXT_KEY = KEY;
