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

const ID = '33333333-3333-4333-8333-333333333333';

describe('/sessions redirects to the one Sessions page at / (IMM-2939)', () => {
	it('is a permanent redirect to the bare address', () => {
		const r = target('https://huddle.test/sessions');
		expect(r.status).toBe(308);
		expect(r.location).toBe('/');
	});

	it('keeps a session the old address named, and its tab', () => {
		expect(target(`https://huddle.test/sessions?session=${ID}`).location).toBe(`/?session=${ID}`);
		expect(target(`https://huddle.test/sessions?session=${ID}&tab=participants`).location).toBe(`/?session=${ID}&tab=participants`);
	});

	it('drops a session that is not an id, so a phone lands on the list', () => {
		expect(target('https://huddle.test/sessions?session=nope').location).toBe('/');
	});

	it('carries the old list filters across (IMM-2943), the project under its new name, so the pane header applies them', () => {
		expect(target('https://huddle.test/sessions?organization=acme&state=running').location).toBe('/?state=running&organization=acme');
		expect(target('https://huddle.test/sessions?project=web&model=claude-3&updated=24h').location).toBe('/?in=web&model=claude-3&updated=24h');
		expect(target('https://huddle.test/sessions?organization=acme-labs').location).toBe('/?organization=acme-labs');
		expect(target(`https://huddle.test/sessions?session=${ID}&organization=acme`).location).toBe(`/?session=${ID}&organization=acme`);
		// The scope (IMM-2947) goes across too, so the Admin's link to an organization's sessions opens in Everyone.
		expect(target('https://huddle.test/sessions?organization=acme&scope=all').location).toBe('/?organization=acme&scope=all');
		expect(target('https://huddle.test/sessions?unknown=1').location).toBe('/');
	});

	it('is where /activity ends (it redirects to /sessions with its query)', () => {
		expect(target(`https://huddle.test/sessions?session=${ID}&updated=1h`).location).toBe(`/?session=${ID}&updated=1h`);
	});
});
