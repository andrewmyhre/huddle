import { CHIPS, LIVE_CHIPS, UPDATED_WINDOWS, type ActivityFilters, type Chip } from '$lib/activity';

/**
 * The Activity page's filters as tuples (IMM-2785): a field, an operator and
 * a value, shown as one chip each in the smart filter panel. This is a view
 * of ActivityFilters, which stays the shape the URL and the listing use
 * (parseFilters, filtersQuery), so every old link opens unchanged: the URL is
 * the only copy and tuples are derived from it and compiled back to it.
 *
 * State is the one field with several tuples and two operators. Its tuples
 * compile to the set of chips the old bar had pressed (the `state` param):
 * the `=` values are united (`live` is the default live states, `all` every
 * state, `none` no state), and the `!=` values are taken away from that; with
 * only `!=` tuples the start is every state. The other fields hold one value
 * each and have the one operator `=`.
 */

export type TupleField = 'state' | 'organization' | 'project' | 'model' | 'updated';
export type TupleOp = '=' | '!=';
export type Tuple = { field: TupleField; op: TupleOp; value: string };

/** The fields in the order the panel lists them and the chips are shown. */
export const TUPLE_FIELDS: readonly TupleField[] = ['state', 'organization', 'project', 'model', 'updated'];

export const FIELD_LABELS: Record<TupleField, string> = {
	state: 'State',
	organization: 'Organization',
	project: 'Project',
	model: 'Model',
	updated: 'Updated'
};

export const OP_LABELS: Record<TupleOp, string> = { '=': 'is', '!=': 'is not' };

/** The operators a field offers. */
export function opsFor(field: TupleField): readonly TupleOp[] {
	return field === 'state' ? ['=', '!='] : ['='];
}

/** State values that stand for a set of states rather than one. */
export const STATE_SETS = ['live', 'all', 'none'] as const;
const isStateSet = (v: string) => (STATE_SETS as readonly string[]).includes(v);
const isChip = (v: string): v is Chip => (CHIPS as readonly string[]).includes(v);

/** The states a state tuple stands for. */
function statesOf(value: string): Chip[] {
	if (value === 'live') return [...LIVE_CHIPS];
	if (value === 'all') return [...CHIPS];
	return isChip(value) ? [value] : [];
}

/**
 * The tuples that say which states are shown, in the form that needs the
 * fewest: a set alone (live, all, none), the live states with some added
 * (`live`, `is stopped`) or taken away (`live`, `is not idle`), every state
 * but some, or just the states. A tie goes in that order.
 */
function stateTuples(chips: ReadonlySet<Chip>): Tuple[] {
	const mk = (op: TupleOp, value: string): Tuple => ({ field: 'state', op, value });
	const same = (a: readonly Chip[]) => a.length === chips.size && a.every((c) => chips.has(c));
	if (same(LIVE_CHIPS)) return [mk('=', 'live')];
	if (same(CHIPS)) return [mk('=', 'all')];
	if (chips.size === 0) return [mk('=', 'none')];
	const live = new Set<Chip>(LIVE_CHIPS);
	const candidates: Tuple[][] = [];
	const extra = CHIPS.filter((c) => chips.has(c) && !live.has(c));
	const gone = LIVE_CHIPS.filter((c) => !chips.has(c));
	if (gone.length === 0) candidates.push([mk('=', 'live'), ...extra.map((c) => mk('=', c))]);
	else if (extra.length === 0) candidates.push([mk('=', 'live'), ...gone.map((c) => mk('!=', c))]);
	candidates.push(CHIPS.filter((c) => !chips.has(c)).map((c) => mk('!=', c)));
	candidates.push(CHIPS.filter((c) => chips.has(c)).map((c) => mk('=', c)));
	return candidates.reduce((best, c) => (c.length < best.length ? c : best));
}

/** The tuples for a set of filters: always a state tuple, then each other filter that is set. */
export function tuplesFromFilters(f: ActivityFilters): Tuple[] {
	const out = stateTuples(f.chips);
	if (f.orgID) out.push({ field: 'organization', op: '=', value: f.orgID });
	if (f.projectID) out.push({ field: 'project', op: '=', value: f.projectID });
	if (f.model) out.push({ field: 'model', op: '=', value: f.model });
	if (f.updated) out.push({ field: 'updated', op: '=', value: f.updated });
	return out;
}

/** The filters a list of tuples asks for. The first `is` tuple of a single-valued field wins; an `is not` on one is ignored. */
export function filtersFromTuples(tuples: readonly Tuple[]): ActivityFilters {
	const states = tuples.filter((t) => t.field === 'state');
	const plus = states.filter((t) => t.op === '=');
	const minus = states.filter((t) => t.op === '!=');
	let chips: Set<Chip>;
	if (states.length === 0) chips = new Set(LIVE_CHIPS);
	else {
		chips = plus.length === 0 ? new Set(CHIPS) : new Set(plus.flatMap((t) => statesOf(t.value)));
		for (const t of minus) for (const c of statesOf(t.value)) chips.delete(c);
	}
	const one = (field: TupleField) => tuples.find((t) => t.field === field && t.op === '=')?.value ?? '';
	const updated = one('updated');
	return {
		chips,
		orgID: one('organization'),
		projectID: one('project'),
		model: one('model'),
		updated: UPDATED_WINDOWS.some((w) => w.value === updated) ? updated : ''
	};
}

/**
 * The tuples with one added. A single-valued field is replaced. For state, a
 * set (live, all, none) replaces every other state tuple, the same value with
 * the other operator is replaced, and `is not` drops none (nothing to take
 * from). Other chips just join, unless only `is not` tuples are there (every
 * state but those, so it is already in): states are united, so `live` and `is stopped`
 * is the live states and stopped.
 */
export function addTuple(tuples: readonly Tuple[], t: Tuple): Tuple[] {
	// Only `is not` tuples mean every state but those, so another state is already in, unless a tuple took it out.
	const states = tuples.filter((x) => x.field === 'state');
	if (t.field === 'state' && t.op === '=' && !isStateSet(t.value) && states.length > 0 && states.every((x) => x.op === '!=')) {
		const rest = tuples.filter((x) => !(x.field === 'state' && x.value === t.value));
		// Nothing left to take away: every state, which is not the default (live).
		return rest.some((x) => x.field === 'state') ? rest : [...rest, { field: 'state', op: '=', value: 'all' }];
	}
	return put(tuples, t);
}

function put(tuples: readonly Tuple[], t: Tuple): Tuple[] {
	if (t.field !== 'state') return [...tuples.filter((x) => x.field !== t.field), t];
	const drop = (x: Tuple) =>
		x.field === 'state' && (x.value === t.value || (isStateSet(t.value) && t.op === '=') || (t.op === '!=' && x.value === 'none'));
	return [...tuples.filter((x) => !drop(x)), t];
}

/** The tuples with the one at `index` replaced. */
export function replaceTuple(tuples: readonly Tuple[], index: number, t: Tuple): Tuple[] {
	return put(tuples.filter((_, i) => i !== index), t);
}

/** The tuples without the one at `index`. */
export function removeTuple(tuples: readonly Tuple[], index: number): Tuple[] {
	return tuples.filter((_, i) => i !== index);
}

/**
 * Whether a chip can be removed. The default state (`state is live`) is what
 * no state filter means, so removing it would change nothing: it can only be
 * edited.
 */
export function canRemove(t: Tuple): boolean {
	return !(t.field === 'state' && t.op === '=' && t.value === 'live');
}

/** The fields still free to add: a single-valued field once set is edited, not added again. */
export function addableFields(tuples: readonly Tuple[], available: readonly TupleField[]): TupleField[] {
	return available.filter((f) => f === 'state' || !tuples.some((t) => t.field === f));
}
