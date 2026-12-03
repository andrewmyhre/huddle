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

describe('/activity redirects straight to / (IMM-2847, IMM-2939)', () => {
	it('is a permanent redirect to the bare address', () => {
		const r = target('https://huddle.test/activity');
		expect(r.status).toBe(308);
		expect(r.location).toBe('/');
	});

	it('keeps a valid session and its tab, not through /sessions', () => {
		expect(target(`https://huddle.test/activity?session=${ID}`).location).toBe(`/?session=${ID}`);
		expect(target(`https://huddle.test/activity?session=${ID}&tab=participants`).location).toBe(`/?session=${ID}&tab=participants`);
	});

	it('carries the old list filters across (IMM-2943), the project as `in`, and drops a session that is not an id', () => {
		expect(target('https://huddle.test/activity?state=running%2Cstopped&project=donk&updated=1h').location).toBe('/?state=running%2Cstopped&in=donk&updated=1h');
		expect(target('https://huddle.test/activity?organization=acme&session=nope').location).toBe('/?organization=acme');
	});
});
