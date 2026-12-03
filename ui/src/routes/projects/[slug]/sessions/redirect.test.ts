import { describe, it, expect } from 'vitest';
import { load } from './+page';

type Args = Parameters<typeof load>[0];
const run = (slug: string, search = '') => {
	try {
		load({ params: { slug }, url: new URL(`https://huddle.test/projects/${slug}/sessions${search}`) } as unknown as Args);
	} catch (e) {
		return e as { status: number; location: string };
	}
	throw new Error('did not redirect');
};

describe('the old /projects/<ref>/sessions (IMM-2779)', () => {
	it('redirects permanently to the project page, whether the ref is a slug or an old id', () => {
		expect(run('research')).toMatchObject({ status: 308, location: '/projects/research' });
		const id = '11111111-1111-4111-8111-111111111111';
		expect(run(id)).toMatchObject({ status: 308, location: `/projects/${id}` });
	});

	it('keeps the query, so the page can select the organization', () => {
		expect(run('general', '?org=acme').location).toBe('/projects/general?org=acme');
	});

	it('encodes the ref', () => {
		expect(run('a b').location).toBe('/projects/a%20b');
	});
});
