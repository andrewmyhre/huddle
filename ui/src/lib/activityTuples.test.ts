import { describe, it, expect } from 'vitest';
import { CHIPS, LIVE_CHIPS, filtersQuery, parseFilters, type ActivityFilters, type Chip } from '$lib/activity';
import {
	addTuple,
	addableFields,
	canRemove,
	filtersFromTuples,
	opsFor,
	removeTuple,
	replaceTuple,
	tuplesFromFilters,
	type Tuple
} from '$lib/activityTuples';

const t = (field: Tuple['field'], op: Tuple['op'], value: string): Tuple => ({ field, op, value });
const f = (over: Partial<ActivityFilters> = {}): ActivityFilters => ({
	chips: new Set<Chip>(LIVE_CHIPS),
	orgID: '',
	projectID: '',
	model: '',
	updated: '',
	...over
});
const sorted = (s: Set<Chip>) => CHIPS.filter((c) => s.has(c));
/** URL -> tuples -> filters -> URL, the way the page goes. */
const viaTuples = (qs: string) => filtersQuery(filtersFromTuples(tuplesFromFilters(parseFilters(new URLSearchParams(qs)))));

describe('tuplesFromFilters', () => {
	it('shows the default as the one tuple state is live, so the empty state is one chip', () => {
		expect(tuplesFromFilters(f())).toEqual([t('state', '=', 'live')]);
	});

	it('lists a few states as is tuples, in the chips order', () => {
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(['stopped', 'running']) }))).toEqual([t('state', '=', 'running'), t('state', '=', 'stopped')]);
	});

	it('writes the live states with some added as live and an is tuple each', () => {
		expect(tuplesFromFilters(f({ chips: new Set<Chip>([...LIVE_CHIPS, 'stopped']) }))).toEqual([t('state', '=', 'live'), t('state', '=', 'stopped')]);
	});

	it('writes the live states with some taken away as live and an is not tuple each', () => {
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(LIVE_CHIPS.filter((c) => c !== 'idle')) }))).toEqual([t('state', '=', 'live'), t('state', '!=', 'idle')]);
	});

	it('writes a nearly full set as is not tuples', () => {
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(CHIPS.filter((c) => c !== 'idle')) }))).toEqual([t('state', '!=', 'idle')]);
		// Live and stopped and failed is every state but interrupted: one tuple beats live and two.
		expect(tuplesFromFilters(f({ chips: new Set<Chip>([...LIVE_CHIPS, 'stopped', 'failed']) }))).toEqual([t('state', '!=', 'interrupted')]);
	});

	it('prefers the form with fewer tuples, and the positive form on a tie', () => {
		// 4 states: 4 is tuples beat 5 is not tuples.
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(['running', 'queued', 'stopped', 'failed']) })).every((x) => x.op === '=')).toBe(true);
		// 5 states with one live missing: live and is not lost (2), not 5.
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(CHIPS.slice(0, 5)) }))).toEqual([t('state', '=', 'live'), t('state', '!=', 'lost')]);
	});

	it('names every state and no state', () => {
		expect(tuplesFromFilters(f({ chips: new Set<Chip>(CHIPS) }))).toEqual([t('state', '=', 'all')]);
		expect(tuplesFromFilters(f({ chips: new Set<Chip>() }))).toEqual([t('state', '=', 'none')]);
	});

	it('adds a tuple for each of organization, project, model and updated that is set', () => {
		expect(tuplesFromFilters(f({ orgID: 'o', projectID: 'p', model: 'm', updated: '1h' }))).toEqual([
			t('state', '=', 'live'),
			t('organization', '=', 'o'),
			t('project', '=', 'p'),
			t('model', '=', 'm'),
			t('updated', '=', '1h')
		]);
	});
});

describe('filtersFromTuples', () => {
	it('no tuples is the default filters', () => {
		expect(filtersFromTuples([])).toEqual(f());
	});

	it('unites is tuples and takes is not tuples away', () => {
		expect(sorted(filtersFromTuples([t('state', '=', 'running'), t('state', '=', 'idle')]).chips)).toEqual(['running', 'idle']);
		expect(sorted(filtersFromTuples([t('state', '!=', 'idle')]).chips)).toEqual(CHIPS.filter((c) => c !== 'idle'));
		expect(sorted(filtersFromTuples([t('state', '=', 'live'), t('state', '!=', 'idle')]).chips)).toEqual(LIVE_CHIPS.filter((c) => c !== 'idle'));
		expect(sorted(filtersFromTuples([t('state', '=', 'running'), t('state', '!=', 'running')]).chips)).toEqual([]);
	});

	it('reads the sets live, all and none', () => {
		expect(sorted(filtersFromTuples([t('state', '=', 'all')]).chips)).toEqual([...CHIPS]);
		expect(sorted(filtersFromTuples([t('state', '=', 'none')]).chips)).toEqual([]);
		expect(sorted(filtersFromTuples([t('state', '=', 'live')]).chips)).toEqual([...LIVE_CHIPS]);
	});

	it('ignores a state value it does not know', () => {
		expect(sorted(filtersFromTuples([t('state', '=', 'bogus')]).chips)).toEqual([]);
	});

	it('takes the first tuple of a single-valued field, and not an is not on it', () => {
		const g = filtersFromTuples([t('project', '!=', 'x'), t('project', '=', 'a'), t('project', '=', 'b'), t('model', '=', 'm')]);
		expect(g.projectID).toBe('a');
		expect(g.model).toBe('m');
	});

	it('drops an updated window it does not know, as the URL does', () => {
		expect(filtersFromTuples([t('updated', '=', '2y')]).updated).toBe('');
		expect(filtersFromTuples([t('updated', '=', '7d')]).updated).toBe('7d');
	});
});

describe('the URL round trip', () => {
	it.each([
		'',
		'state=running',
		'state=running,stopped',
		'state=',
		'state=running,queued,waiting,stopping,idle,lost,stopped,failed,interrupted',
		'state=running,queued,waiting,stopping,idle,stopped,failed,interrupted',
		'organization=o-1&project=p-1&model=claude-opus-5-5&updated=24h',
		'state=failed&project=huddle-go',
		'project=huddle-go&organization=acme'
	])('keeps ?%s', (qs) => {
		// Same query as the page writes for it, and the tuples of that query are stable.
		const once = viaTuples(qs);
		expect(once).toBe(filtersQuery(parseFilters(new URLSearchParams(qs))));
		expect(viaTuples(once)).toBe(once);
	});

	it('opens an old link exactly as the old bar did: its params are the ones the page writes', () => {
		const old = 'state=stopped%2Cfailed&organization=org-a&project=p-hg&model=m&updated=1h';
		const filters = parseFilters(new URLSearchParams(old));
		expect(filtersQuery(filtersFromTuples(tuplesFromFilters(filters)))).toBe(filtersQuery(filters));
		expect(filters.projectID).toBe('p-hg');
	});

	it('an is not tuple lands in the old state param', () => {
		const q = filtersQuery(filtersFromTuples([t('state', '!=', 'stopped')]));
		expect(new URLSearchParams(q).get('state')).toBe('running,queued,waiting,stopping,idle,lost,failed,interrupted');
	});
});

describe('addTuple', () => {
	it('replaces a single-valued field instead of adding a second', () => {
		expect(addTuple([t('project', '=', 'a'), t('model', '=', 'm')], t('project', '=', 'b'))).toEqual([t('model', '=', 'm'), t('project', '=', 'b')]);
	});

	it('an is state joins the others: live and is stopped is the live states and stopped', () => {
		const next = addTuple([t('state', '=', 'live')], t('state', '=', 'stopped'));
		expect(next).toEqual([t('state', '=', 'live'), t('state', '=', 'stopped')]);
		expect(sorted(filtersFromTuples(next).chips)).toEqual(sorted(new Set<Chip>([...LIVE_CHIPS, 'stopped'])));
	});

	it('a set replaces every other state tuple, and keeps the other fields', () => {
		expect(addTuple([t('state', '=', 'running'), t('state', '!=', 'idle'), t('model', '=', 'm')], t('state', '=', 'all'))).toEqual([
			t('model', '=', 'm'),
			t('state', '=', 'all')
		]);
	});

	it('an is state beside only is not tuples is already in, and re-adds one taken out', () => {
		// Every state but interrupted already has failed in it; adding is failed must not narrow it to failed.
		const list = [t('state', '!=', 'interrupted'), t('model', '=', 'm')];
		expect(addTuple(list, t('state', '=', 'failed'))).toEqual(list);
		expect(addTuple([t('state', '!=', 'interrupted')], t('state', '=', 'interrupted'))).toEqual([t('state', '=', 'all')]);
		expect(sorted(filtersFromTuples(addTuple([t('state', '!=', 'interrupted')], t('state', '=', 'failed'))).chips)).toEqual(CHIPS.filter((c) => c !== 'interrupted'));
	});

	it('an is not state keeps live, so live except idle is expressible', () => {
		const next = addTuple([t('state', '=', 'live')], t('state', '!=', 'idle'));
		expect(next).toEqual([t('state', '=', 'live'), t('state', '!=', 'idle')]);
		expect(sorted(filtersFromTuples(next).chips)).toEqual(LIVE_CHIPS.filter((c) => c !== 'idle'));
	});

	it('an is not state drops none, which has nothing to take from', () => {
		expect(addTuple([t('state', '=', 'none')], t('state', '!=', 'idle'))).toEqual([t('state', '!=', 'idle')]);
	});

	it('the same state with the other operator replaces it, and the same tuple twice is one', () => {
		expect(addTuple([t('state', '=', 'running')], t('state', '!=', 'running'))).toEqual([t('state', '!=', 'running')]);
		expect(addTuple([t('state', '=', 'running')], t('state', '=', 'running'))).toEqual([t('state', '=', 'running')]);
	});
});

describe('replaceTuple and removeTuple', () => {
	const list = [t('state', '=', 'running'), t('state', '=', 'idle'), t('project', '=', 'a')];

	it('edits a value in place', () => {
		expect(replaceTuple(list, 2, t('project', '=', 'b'))).toEqual([t('state', '=', 'running'), t('state', '=', 'idle'), t('project', '=', 'b')]);
	});

	it('edits an operator', () => {
		expect(replaceTuple(list, 0, t('state', '!=', 'running'))).toEqual([t('state', '=', 'idle'), t('project', '=', 'a'), t('state', '!=', 'running')]);
	});

	it('editing live to one state is that state alone', () => {
		expect(sorted(filtersFromTuples(replaceTuple([t('state', '=', 'live')], 0, t('state', '=', 'waiting'))).chips)).toEqual(['waiting']);
	});

	it('moving a state onto one already there leaves one', () => {
		expect(replaceTuple(list, 0, t('state', '=', 'idle'))).toEqual([t('project', '=', 'a'), t('state', '=', 'idle')]);
	});

	it('removes only the one at the index', () => {
		expect(removeTuple(list, 1)).toEqual([t('state', '=', 'running'), t('project', '=', 'a')]);
		expect(removeTuple(list, 5)).toEqual(list);
	});

	it('removing the last state tuple is the default states again', () => {
		expect(sorted(filtersFromTuples(removeTuple([t('state', '=', 'failed')], 0)).chips)).toEqual([...LIVE_CHIPS]);
	});
});

describe('fields and operators', () => {
	it('only state has is not', () => {
		expect(opsFor('state')).toEqual(['=', '!=']);
		for (const field of ['organization', 'project', 'model', 'updated'] as const) expect(opsFor(field)).toEqual(['=']);
	});

	it('offers a set field once, and state always', () => {
		const all = ['state', 'organization', 'project', 'model', 'updated'] as const;
		expect(addableFields([t('state', '=', 'live'), t('project', '=', 'a')], all)).toEqual(['state', 'organization', 'model', 'updated']);
	});

	it('does not offer a field the page has no use for', () => {
		expect(addableFields([], ['state', 'project'])).toEqual(['state', 'project']);
	});

	it('the default state tuple cannot be removed, any other can', () => {
		expect(canRemove(t('state', '=', 'live'))).toBe(false);
		expect(canRemove(t('state', '!=', 'live'))).toBe(true);
		expect(canRemove(t('state', '=', 'all'))).toBe(true);
		expect(canRemove(t('project', '=', 'live'))).toBe(true);
	});
});
