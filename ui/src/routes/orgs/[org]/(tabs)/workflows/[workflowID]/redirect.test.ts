import { describe, expect, it } from 'vitest';
import { load } from './+page';

describe('the classic workflow URL (IMM-3231)', () => {
	it('redirects to the workflow editor, keeping the org and the workflow', () => {
		let thrown: { status?: number; location?: string } | undefined;
		try {
			load({ params: { org: 'acme', workflowID: 'w1' } } as never);
		} catch (e) {
			thrown = e as { status?: number; location?: string };
		}
		expect(thrown?.status).toBe(308);
		expect(thrown?.location).toBe('/orgs/acme/workflows/w1/editor');
	});
});
