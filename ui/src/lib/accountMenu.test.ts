import { describe, expect, it } from 'vitest';
import { accountMenu } from './accountMenu';

describe('the Account menu (IMM-2941)', () => {
	it('lists Connections, Subscriptions, Tokens, Appearance and Activity, with their addresses', () => {
		expect(accountMenu('/account').map((i) => [i.label, i.href])).toEqual([
			['Connections', '/account'],
			['Subscriptions', '/account/subscriptions'],
			['Tokens', '/account/tokens'],
			['Appearance', '/account/appearance'],
			['Activity', '/']
		]);
	});

	it.each([
		['/account', 'connections'],
		['/account/', 'connections'],
		['/account/subscriptions', 'subscriptions'],
		['/account/tokens', 'tokens'],
		['/account/appearance', 'appearance']
	])('marks only %s as the open entry (%s)', (path, key) => {
		expect(accountMenu(path).filter((i) => i.current).map((i) => i.key)).toEqual([key]);
	});

	it('never marks Activity: it leaves the section for the home page (step H gives it a target)', () => {
		expect(accountMenu('/').filter((i) => i.current)).toEqual([]);
	});
});
