import { describe, expect, it } from 'vitest';
import { isOwnPersonal, isSharedPersonal, orgLabel, switcherGroups } from './orgLabel';

const team = (name: string) => ({ name });
const mine = { name: 'Renamed by me', personal: true, created_by: 'u1' };
const mineNoOwner = { name: 'Personal', personal: true };
const theirs = { name: 'Personal', personal: true, created_by: 'u2' };
const owner = (s: string) => (s === 'u2' ? 'Bo' : s);

describe('orgLabel (IMM-2737)', () => {
	it('names the own personal organization Personal, from the flag and never from its name', () => {
		expect(orgLabel(mine, 'u1', owner)).toBe('Personal');
		expect(orgLabel(mineNoOwner, 'u1', owner)).toBe('Personal');
		expect(isOwnPersonal(mine, 'u1')).toBe(true);
	});

	it("names another user's personal organization \"<owner>'s projects\", and falls back to the subject", () => {
		expect(orgLabel(theirs, 'u1', owner)).toBe("Bo's projects");
		expect(orgLabel({ ...theirs, created_by: 'u3' }, 'u1', owner)).toBe("u3's projects");
		expect(isSharedPersonal(theirs, 'u1')).toBe(true);
		expect(isOwnPersonal(theirs, 'u1')).toBe(false);
	});

	it('leaves a team organization with its own name, even one called Personal', () => {
		expect(orgLabel(team('Personal'), 'u1', owner)).toBe('Personal');
		expect(orgLabel({ name: 'Acme', personal: false, created_by: 'u2' }, 'u1', owner)).toBe('Acme');
	});

	it('orders own Personal, then teams by name, then personal organizations shared with the user', () => {
		const groups = switcherGroups([theirs, team('bolt'), mine, team('Acme')], 'u1', owner);
		expect(groups.map((g) => g.map((o) => orgLabel(o, 'u1', owner)))).toEqual([['Personal'], ['Acme', 'bolt'], ["Bo's projects"]]);
	});

	it('leaves out an empty group, so no divider stands beside nothing', () => {
		expect(switcherGroups([team('Acme'), theirs], 'u1', owner)).toHaveLength(2);
		expect(switcherGroups([team('Acme')], 'u1', owner)).toHaveLength(1);
		expect(switcherGroups([], 'u1', owner)).toHaveLength(0);
	});
});
