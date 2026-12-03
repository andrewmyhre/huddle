import { describe, it, expect } from 'vitest';
import { activeCount, changeOf, filterChoices, filterRows, matchesSearch, parseListFilters, resolveListRefs, tuplesOf, withListFilters, type ListFilters } from './sessionFilters';
import { LIVE_CHIPS } from './activity';
import { sessionRow } from './testing/sessionFixtures';

const NOW = Date.parse('2026-11-20T12:00:00Z');
const none = (): ListFilters => parseListFilters(new URLSearchParams(''));
const q = (s: string) => parseListFilters(new URLSearchParams(s));
const bolt = { id: 'o-2', slug: 'bolt', name: 'Bolt' };

const rows = [
	sessionRow({ id: 'a', title: 'Fix login', status: 'running', state: 'running', model: 'claude-3-opus', updated_at: '2026-11-20T11:30:00Z' }),
	sessionRow({ id: 'b', title: 'Write docs', status: 'idle', state: 'idle', model: 'claude-4', updated_at: '2026-11-20T08:00:00Z', project: { id: 'p-2', slug: 'site', name: 'Site' } }),
	sessionRow({ id: 'c', title: 'Needs answer', status: 'running', state: 'waiting', waiting: true, organization: bolt, model: 'claude-4', updated_at: '2026-11-18T08:00:00Z' }),
	sessionRow({ id: 'd', title: '', status: 'failed', state: 'failed', organization: bolt, project: { id: 'p-3', slug: 'api', name: 'Api' }, model: '', provider_name: 'Anthropic', updated_at: '2026-11-20T11:00:00Z' })
];
const ids = (f: ListFilters) => filterRows(rows, f, NOW).map((r) => r.id);

describe('parseListFilters', () => {
	it('is no filter at all for a bare query: every listed state, failed included', () => {
		const f = none();
		expect(f).toEqual({ search: '', state: null, org: '', project: '', model: '', updated: '', sort: null, scope: 'mine' });
		expect(ids(f)).toEqual(['a', 'b', 'c', 'd']);
	});

	it('reads each parameter by the old page\'s names, the project as `in`', () => {
		const f = q('q=docs&state=running,idle&organization=acme&in=web&model=claude-4&updated=24h&sort=name');
		expect(f.search).toBe('docs');
		expect([...f.state!]).toEqual(['running', 'idle']);
		expect(f.org).toBe('acme');
		expect(f.project).toBe('web');
		expect(f.model).toBe('claude-4');
		expect(f.updated).toBe('24h');
		expect(f.sort).toBe('name');
	});

	it('treats a present empty state as none, and a state of only unknown names as no filter, and drops an unknown window or sort', () => {
		expect(q('state=').state).toEqual(new Set());
		expect(q('state=bogus').state).toBeNull();
		expect([...q('state=bogus,idle').state!]).toEqual(['idle']);
		expect(q('updated=3y').updated).toBe('');
		expect(q('sort=random').sort).toBeNull();
	});

	it('does not read `project` as the filter: on this page it is the New session form\'s preselect', () => {
		expect(q('new=1&project=p-1').project).toBe('');
	});
});

describe('withListFilters', () => {
	const at = (s: string) => new URL(`https://huddle.test/${s}`);

	it('writes a filter and keeps the other parameters (the selected session, its tab)', () => {
		const url = at('?session=s-1&tab=participants');
		expect(withListFilters(url, none(), { org: 'acme' })).toBe('/?session=s-1&tab=participants&organization=acme');
	});

	it('replaces what was there, and an empty value leaves the parameter out', () => {
		const url = at('?q=old&model=m1&session=s-1');
		const cur = q('q=old&model=m1&session=s-1');
		expect(withListFilters(url, cur, { search: 'new', model: '' })).toBe('/?session=s-1&q=new');
	});

	it('writes a state set even when it is the live states, since an absent state means no filter here', () => {
		expect(withListFilters(at(''), none(), { state: new Set(LIVE_CHIPS) })).toBe('/?state=running%2Cqueued%2Cwaiting%2Cstopping%2Cidle%2Clost');
		expect(withListFilters(at(''), none(), { state: new Set() })).toBe('/?state=');
		expect(withListFilters(at('?state=idle'), q('state=idle'), { state: null })).toBe('/');
	});

	it('writes the sort, and an all-blank search not at all', () => {
		expect(withListFilters(at(''), none(), { sort: 'updated' })).toBe('/?sort=updated');
		expect(withListFilters(at(''), none(), { search: '   ' })).toBe('/');
	});

	it('writes the scope only when it is Everyone: Mine is the default and stays out of the address', () => {
		expect(withListFilters(at(''), none(), { scope: 'all' })).toBe('/?scope=all');
		expect(withListFilters(at('?scope=all'), q('scope=all'), { scope: 'mine' })).toBe('/');
		expect(withListFilters(at('?session=s-1'), none(), { scope: 'all' })).toBe('/?session=s-1&scope=all');
	});

	it('round-trips every dimension', () => {
		const f = q('q=a+b&state=idle,failed,stopped&organization=o&in=p&model=m&updated=7d&sort=auto&scope=all');
		expect(q(withListFilters(at(''), none(), f).split('?')[1])).toEqual(f);
	});
});

describe('the scope (IMM-2947)', () => {
	it('is Mine unless the address says all; anything else is Mine', () => {
		expect(none().scope).toBe('mine');
		expect(q('scope=all').scope).toBe('all');
		expect(q('scope=everyone').scope).toBe('mine');
		expect(q('scope=').scope).toBe('mine');
	});
	it('counts as one filter when it is Everyone, and not at all when it is Mine', () => {
		expect(activeCount(q('scope=all'))).toBe(1);
		expect(activeCount(q('scope=all&model=m&state=idle'))).toBe(3);
		expect(activeCount(q('scope=mine'))).toBe(0);
	});
	it('does not change which rows the browser lets through: the scope is the server\'s', () => {
		expect(ids(q('scope=all'))).toEqual(['a', 'b', 'c', 'd']);
	});
});

describe('resolveListRefs (the old page\'s lookup, IMM-2947)', () => {
	const orgs = [{ id: 'o-1', slug: 'acme' }, { id: 'o-2', slug: 'bolt' }];
	const projects = [
		{ id: 'p-1', slug: 'web', organization_id: 'o-1' },
		{ id: 'p-2', slug: 'web', organization_id: 'o-2' },
		{ id: 'p-3', slug: 'api', organization_id: 'o-2' }
	];
	const f = (org: string, project = '') => ({ org, project });
	it('passes an id, and looks a slug up', () => {
		expect(resolveListRefs(f('o-2'), orgs, projects, true)).toMatchObject({ orgID: 'o-2', pending: false, drop: null, notice: '' });
		expect(resolveListRefs(f('bolt'), orgs, projects, true)).toMatchObject({ orgID: 'o-2' });
		expect(resolveListRefs(f('', 'api'), orgs, projects, true)).toMatchObject({ projectID: 'p-3' });
		expect(resolveListRefs(f(''), orgs, projects, true)).toEqual({ orgID: '', projectID: '', pending: false, drop: null, notice: '' });
	});
	it('holds while the lists are not in, instead of reading everything', () => {
		expect(resolveListRefs(f('bolt'), [], [], false)).toMatchObject({ orgID: '', pending: true, drop: null });
		expect(resolveListRefs(f('', 'api'), orgs, [], false)).toMatchObject({ projectID: '', pending: true });
	});
	it('drops an organization nothing is called, saying so', () => {
		const r = resolveListRefs(f('nope'), orgs, projects, true);
		expect(r).toMatchObject({ orgID: '', pending: false, drop: { org: '' } });
		expect(r.notice).toBe('There is no organization "nope" you can see, so that filter was dropped.');
	});
	it('drops a project nothing is called, and says both when both are unknown', () => {
		expect(resolveListRefs(f('', 'zz'), orgs, projects, true).notice).toBe('There is no project "zz" you can see, so that filter was dropped.');
		const r = resolveListRefs(f('nope', 'zz'), orgs, projects, true);
		expect(r.drop).toEqual({ org: '', project: '' });
		expect(r.notice).toBe('There is no organization "nope" you can see. There is no project "zz" you can see, so that filter was dropped.');
	});
	it('looks a project up inside its organization, and asks for the organization when a slug is in several', () => {
		expect(resolveListRefs(f('o-2', 'web'), orgs, projects, true).projectID).toBe('p-2');
		expect(resolveListRefs(f('acme', 'web'), orgs, projects, true).projectID).toBe('p-1');
		const r = resolveListRefs(f('', 'web'), orgs, projects, true);
		expect(r).toMatchObject({ projectID: '', drop: { project: '' } });
		expect(r.notice).toContain('More than one organization has a project "web"');
	});
	it('asks for the organization by id when two are called the same', () => {
		const r = resolveListRefs(f('acme'), [...orgs, { id: 'o-9', slug: 'acme' }], projects, true);
		expect(r).toMatchObject({ orgID: '', drop: { org: '' } });
		expect(r.notice).toBe('More than one organization is called "acme"; choose one by its id, so that filter was dropped.');
	});

	it('a project of another organization than the one named is not found', () => {
		expect(resolveListRefs(f('acme', 'api'), orgs, projects, true)).toMatchObject({ projectID: '', drop: { project: '' } });
	});
});

describe('search', () => {
	it('matches the name, case-insensitively', () => {
		expect(ids(q('q=LOGIN'))).toEqual(['a']);
	});
	it('matches the details: organization, project and model', () => {
		expect(ids(q('q=bolt'))).toEqual(['c', 'd']);
		expect(ids(q('q=site'))).toEqual(['b']);
		expect(ids(q('q=claude-4'))).toEqual(['b', 'c']);
	});
	it('needs every word, in any order, and an untitled row is found as Untitled; a model-less row by its provider', () => {
		expect(ids(q('q=docs+site'))).toEqual(['b']);
		expect(ids(q('q=docs+bolt'))).toEqual([]);
		expect(ids(q('q=untitled'))).toEqual(['d']);
		expect(ids(q('q=anthropic'))).toContain('d');
	});
	it('matches everything when blank', () => {
		expect(matchesSearch(rows[0], '  ')).toBe(true);
	});
});

describe('each filter dimension', () => {
	it('state: the rolled-up state, and Waiting also finds a session needing input', () => {
		expect(ids(q('state=idle'))).toEqual(['b']);
		expect(ids(q('state=waiting'))).toEqual(['c']);
		expect(ids(q('state=failed'))).toEqual(['d']);
		expect(ids(q('state=running,idle'))).toEqual(['a', 'b']);
		expect(ids(q('state='))).toEqual([]);
	});
	it('organization: by id, or by the slug a link carries', () => {
		expect(ids(q('organization=o-2'))).toEqual(['c', 'd']);
		expect(ids(q('organization=bolt'))).toEqual(['c', 'd']);
		expect(ids(q('organization=acme'))).toEqual(['a', 'b']);
		expect(ids(q('organization=nobody'))).toEqual([]);
	});
	it('project: by id or slug', () => {
		expect(ids(q('in=p-2'))).toEqual(['b']);
		expect(ids(q('in=api'))).toEqual(['d']);
	});
	it('model: exactly', () => {
		expect(ids(q('model=claude-4'))).toEqual(['b', 'c']);
		expect(ids(q('model=claude'))).toEqual([]);
	});
	it('updated: within the window, from now', () => {
		// d was updated exactly an hour ago: the window's start is inside it.
		expect(ids(q('updated=1h'))).toEqual(['a', 'd']);
		expect(ids(q('updated=24h'))).toEqual(['a', 'b', 'd']);
		expect(ids(q('updated=7d'))).toEqual(['a', 'b', 'c', 'd']);
	});
	it('all of them together, with the search', () => {
		expect(ids(q('organization=bolt&model=claude-4&state=waiting&q=answer&updated=7d'))).toEqual(['c']);
		expect(ids(q('organization=bolt&model=claude-4&state=waiting&q=nothing'))).toEqual([]);
	});
});

describe('the filter count and the panel tuples', () => {
	it('counts the filters in force, not the search', () => {
		expect(activeCount(none())).toBe(0);
		expect(activeCount(q('q=docs'))).toBe(0);
		expect(activeCount(q('organization=acme'))).toBe(1);
		expect(activeCount(q('organization=acme&in=p-1&model=m&updated=1h'))).toBe(4);
		expect(activeCount(q('state=idle'))).toBe(1);
	});
	it('counts a state and its extra values as the panel shows them (live plus stopped is two)', () => {
		expect(activeCount(q('state=running,queued,waiting,stopping,idle,lost'))).toBe(1);
		expect(activeCount(q('state=running,queued,waiting,stopping,idle,lost,failed'))).toBe(2);
	});
	it('has no state tuple without a state filter, and changeOf reads the panel back', () => {
		expect(tuplesOf(none())).toEqual([]);
		const t = tuplesOf(q('state=idle&organization=o-1&model=m'));
		expect(t.map((x) => x.field)).toEqual(['state', 'organization', 'model']);
		expect(changeOf(t)).toEqual({ state: new Set(['idle']), org: 'o-1', project: '', model: 'm', updated: '' });
		expect(changeOf([{ field: 'model', op: '=', value: 'm' }]).state).toBeNull();
		expect(changeOf([]).state).toBeNull();
	});
});

describe('filterChoices', () => {
	it('offers the lists given and what the sessions name, sorted, with no duplicate', () => {
		const c = filterChoices(rows, [{ id: 'o-1', name: 'Acme', slug: 'acme' }, { id: 'o-9', name: 'Zed', slug: 'zed' }], [{ id: 'p-9', name: 'Zeta', slug: 'zeta', organization_id: 'o-9', organization_slug: 'zed' }]);
		expect(c.orgs.map((o) => o.name)).toEqual(['Acme', 'Bolt', 'Zed']);
		expect(c.projects.map((p) => `${p.orgName}/${p.name}`)).toEqual(['Bolt/Api', 'Acme/Site', 'Acme/Web', 'Zed/Zeta']);
		expect(c.models).toEqual(['claude-3-opus', 'claude-4']);
	});
});
