import { describe, it, expect } from 'vitest';
import { load } from './+page';

// SvelteKit's `redirect` throws a Redirect carrying the status and location.
function target(href: string): { status: number; location: string } {
	try {
		(load as unknown as (e: { url: URL }) => void)({ url: new URL(href) });
	} catch (e) {
		return e as { status: number; location: string };
	}
	throw new Error('did not redirect');
}

describe('/admin redirects to /settings (IMM-2941)', () => {
	it('is permanent (308) and lands on the first section for the bare address', () => {
		const r = target('https://huddle.test/admin');
		expect(r.status).toBe(308);
		expect(r.location).toBe('/settings');
	});

	it('maps ?tab= onto the path', () => {
		expect(target('https://huddle.test/admin?tab=users').location).toBe('/settings/users');
	});

	it('keeps the MCP sign-in outcome the server redirects back with', () => {
		expect(target('https://huddle.test/admin?tab=mcp&mcp_server=docs&mcp_result=connected').location).toBe('/settings/mcp-servers?mcp_server=docs&mcp_result=connected');
	});
});
