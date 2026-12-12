import { describe, it, expect, vi, afterEach } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import type { WorkflowGroup } from '$lib/api/workflowGroups';
import { steps as stepsOf, switchKind, updateStep, type CardKind, type Flow } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, conflictedSwitches, forgetGone, fromServer, goneRecords, markSaved, openSwitches, planSave, removeSwitches, resumeSwitches, settleSwitches, storedSwitches, type Ids, type SwitchEntry, type Op, type Saved } from './serverFlow';

// IMM-3252: a step's type switch saved as a replacement on the fake server: create the new step, move every link and
// answer link to it, remove the old one; what each direction keeps and drops; a failure part way, then a retry.

const PASS = 'bbbbbbbb-0000-4000-8000-000000000001';
const FAIL = 'bbbbbbbb-0000-4000-8000-000000000002';
const HOLD = 'aaaaaaaa-0000-4000-8000-000000000002';
const SHIP = 'aaaaaaaa-0000-4000-8000-000000000001';
const AGAIN = 'cccccccc-0000-4000-8000-000000000001';
const DONE = 'cccccccc-0000-4000-8000-000000000002';
const W = '00000000-0000-4000-8000-00000000aaaa';

function step(id: string, name: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name, prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null, answer: string | null = null) => ({ id, from_step_id: from, to_step_id: to, answer_id: answer }) as WorkflowStepLink;
const score: OutputField = { name: 'score', label: 'Score', type: 'number', description: 'Out of ten', answer_id: PASS, variable: true };
const reason: OutputField = { name: 'reason', label: 'Reason', type: 'text', description: '', answer_id: FAIL };

/**
 * Plan (answers Ship and Hold, Hold ending the run), Review (answers Pass and Fail, a promoted field on Pass and one on
 * Fail, a skill, Fail looping back to Plan), Ship (answers Again, back to Review, and Done).
 */
function graph() {
	return {
		steps: [
			step('a', 'Plan', 0, { answers: [{ id: SHIP, label: 'Ship', condition: '' }, { id: HOLD, label: 'Hold', condition: '' }] }),
			step('b', 'Review', 1, {
				prompt: 'Check {{steps.plan.output}}',
				skill: 'review',
				answers: [{ id: PASS, label: 'Pass', condition: 'looks good' }, { id: FAIL, label: 'Fail', condition: '' }],
				output_fields: [score, reason]
			}),
			step('c', 'Ship', 2, { answers: [{ id: AGAIN, label: 'Again', condition: '' }, { id: DONE, label: 'Done', condition: '' }] })
		],
		links: [link('l1', 'a', 'b'), link('l2', 'a', null, HOLD), link('l3', 'b', 'c'), link('l4', 'b', 'a', FAIL), link('l5', 'c', 'b', AGAIN)]
	};
}

type Server = ReturnType<typeof workflowStepsServer>;
type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: Server): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}
function edit(st: State, next: Flow) {
	goneRecords(next, st.saved, st.ids);
	st.flow = next;
	forgetGone(next, st.ids);
}
const plan = (st: State): Op[] => {
	const p = planSave(st.flow, st.saved, st.ids);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};
/** Saves, then checks a second save writes nothing and a reload draws the same kinds and titles, saving nothing. */
async function saveAndReload(server: Server, st: State): Promise<Op[]> {
	const ops = plan(st);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect({ editable: again.editable, reasons: again.reasons }).toEqual({ editable: true, reasons: [] });
	const kinds = (f: Flow) => stepsOf(f).map((s) => [s.title, s.kind ?? 'prompt', s.outcomes.map((o) => o.label)]);
	expect(kinds(again.flow)).toEqual(kinds(st.flow));
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}
const linkNames = (server: Server) => {
	const { steps, links } = server.state();
	const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
	const answer = (l: WorkflowStepLink) => (l.answer_id ? ` (${steps.find((s) => s.id === l.from_step_id)!.answers!.find((a) => a.id === l.answer_id)!.label})` : '');
	return links.map((l) => `${name(l.from_step_id)}${answer(l)} > ${name(l.to_step_id)}`).sort();
};
const review = (server: Server) => server.state().steps.find((s) => s.name === 'Review')!;
const LINKS = ['Plan (Hold) > End', 'Plan > Review', 'Review (Fail) > Plan', 'Review > Ship', 'Ship (Again) > Review'];


// IMM-3261: a page that dies part way through a switch's writes leaves the old step retired. The journal written before
// the first write lets the next load finish it: the same end state as a clean switch.

function memory() {
	const m = new Map<string, string>();
	return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
}

/** The server's step and link writes, dying (a throw the page never sees the end of) once `allowed` of them have landed. */
function dying(server: Server, allowed: number) {
	let n = 0;
	const write = <T extends object>(api: T, names: string[]): T =>
		new Proxy(api, {
			get(target, prop, receiver) {
				const f = Reflect.get(target, prop, receiver);
				if (typeof f !== 'function' || !names.includes(String(prop))) return f;
				return (...args: unknown[]) => {
					if (n++ >= allowed) throw new Error('the page died');
					return f.apply(target, args);
				};
			}
		});
	return { steps: write(server.steps, ['create', 'patch', 'remove']), links: write(server.links, ['set', 'remove']), writes: () => n };
}

const KINDS: CardKind[] = ['approval', 'workflow'];
const snapshot = (server: Server) => {
	const { steps, links } = server.state();
	const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
	// Ids differ between runs; the shape does not.
	return {
		steps: steps.map((s) => [s.name, s.kind, s.position, s.answers!.map((a) => a.label), s.output_fields!.map((f) => [f.name, f.variable ?? false, f.answer_id ? s.answers!.find((a) => a.id === f.answer_id)?.label : null])]),
		links: linkNames(server),
		to: links.map((l) => name(l.to_step_id)).length
	};
};

describe('a switch left half done is finished on reload (IMM-3261)', () => {
	/** Dies after each write of the switch of Review to `kind` and resumes; every death that left something to finish ends as the clean switch. */
	async function dieEverywhere(make: () => Server, kind: CardKind) {
		const clean = make();
		const c = open(clean);
		edit(c, switchKind(c.flow, 'b', kind));
		const total = plan(c).length;
		await saveAndReload(clean, c);
		const want = snapshot(clean);
		expect(want.links).toEqual(LINKS);

		let resumed = 0;
		const skipped: number[] = [];
		for (let i = 0; i < total; i++) {
			const server = make();
			const st = open(server);
			edit(st, switchKind(st.flow, 'b', kind));
			const storage = memory();
			const journal = storedSwitches(W, storage);
			const d = dying(server, i);
			await expect(applyPlan(plan(st), st.saved, st.ids, d.steps, d.links, undefined, server.groups, journal)).rejects.toThrow();
			expect(d.writes(), `died after ${i} writes`).toBe(i + 1);

			// The reload: a fresh read, the journal from storage, the switch finished.
			const back = server.state() as Saved;
			const entries = storedSwitches(W, storage).read();
			const open_ = openSwitches(entries, back.steps);
			if (open_.length === 0) {
				// Nothing written yet that a reload could see: not started (or already finished): no write, same state.
				skipped.push(i);
				expect(server.state().steps.every((s) => !s.name.startsWith('Replaced: '))).toBe(true);
				expect(server.calls.length).toBe(i);
				continue;
			}
			resumed++;
			const before = server.calls.length;
			await resumeSwitches(open_, back, server.steps, server.links, server.groups);
			expect(server.calls.length).toBeGreaterThan(before);
			expect(snapshot(server), `resumed after ${i} writes`).toEqual(want);
			// The reload draws the same flow, and a save with no edit writes nothing.
			const again = fromServer(back.steps, back.links);
			expect(again.editable).toBe(true);
			const quiet = server.calls.length;
			expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
			expect(server.calls.length).toBe(quiet);
			const fresh = server.state() as Saved;
			const re = fromServer(fresh.steps, fresh.links);
			expect(planSave(re.flow, fresh, re.ids)).toEqual({ ops: [] });
			expect(snapshot(server)).toEqual(want);
			expect(openSwitches(entries, fresh.steps)).toEqual([]);
		}
		// Dying before the first write (nothing to see) or at the last, the position move after the remove (nothing to finish
		// but a position the next save fixes), leaves no open switch; every other death does.
		expect(skipped).toEqual([0, total - 1]);
		expect(resumed).toBe(total - 2);
	}

	for (const kind of KINDS) {
		it(`prompt step to ${kind}: dying after each write, a reload finishes it as a clean switch would`, () => dieEverywhere(() => workflowStepsServer(graph().steps, graph().links), kind));
	}

	it('approval to prompt (its answers and fields made in writes after the create): the same', () => {
		const gate = () => {
			const g = graph();
			g.steps[1] = step('b', 'Review', 1, {
				kind: 'approval',
				prompt: 'Ship it?',
				answers: [{ id: PASS, label: 'Pass', condition: 'looks good' }, { id: FAIL, label: 'Fail', condition: '' }],
				output_fields: [{ name: 'note', label: 'Note', type: 'text', description: '', variable: true }]
			});
			return workflowStepsServer(g.steps, g.links);
		};
		return dieEverywhere(gate, 'prompt');
	});

	it('a clean switch clears its journal entry once the old step is removed', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const journal = storedSwitches(W, memory());
		const ops = plan(st);
		const kinds: number[] = [];
		const watched = { ...journal, write: (e: Parameters<typeof journal.write>[0]) => (kinds.push(e.length), journal.write(e)) };
		await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups, watched);
		// The entry is written before the first write, updated with the replacement's id as the create lands, removed with the old step.
		expect(kinds).toEqual([1, 1, 0]);
		expect(journal.read()).toEqual([]);
	});

	it('drops a journal that no longer matches the server, writing nothing', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const storage = memory();
		const journal = storedSwitches(W, storage);
		const d = dying(server, 2);
		await expect(applyPlan(plan(st), st.saved, st.ids, d.steps, d.links, undefined, server.groups, journal)).rejects.toThrow();
		const entries = journal.read();
		expect(entries).toHaveLength(1);

		// The person fixed it by hand: deleted the retired step. Nothing left to finish.
		const retired = server.state().steps.find((s) => s.name.startsWith('Replaced: '))!;
		await server.steps.remove(retired.id);
		const calls = server.calls.length;
		let back = server.state() as Saved;
		expect(openSwitches(entries, back.steps)).toEqual([]);
		await resumeSwitches(entries, back, server.steps, server.links, server.groups);
		expect(server.calls.length).toBe(calls);

		// Or renamed it, so it is no longer the retired step.
		const again = workflowStepsServer(graph().steps, graph().links);
		const st2 = open(again);
		edit(st2, switchKind(st2.flow, 'b', 'approval'));
		const d2 = dying(again, 1);
		const j2 = storedSwitches(W, memory());
		await expect(applyPlan(plan(st2), st2.saved, st2.ids, d2.steps, d2.links, undefined, again.groups, j2)).rejects.toThrow();
		await again.steps.patch(again.state().steps.find((s) => s.name.startsWith('Replaced: '))!.id, { name: 'Mine now' });
		back = again.state() as Saved;
		const n = again.calls.length;
		await resumeSwitches(j2.read(), back, again.steps, again.links, again.groups);
		expect(again.calls.length).toBe(n);

		// Or the switch never started: the first write did not land.
		const fresh = workflowStepsServer(graph().steps, graph().links);
		const st3 = open(fresh);
		edit(st3, switchKind(st3.flow, 'b', 'approval'));
		const j3 = storedSwitches(W, memory());
		const d3 = dying(fresh, 0);
		await expect(applyPlan(plan(st3), st3.saved, st3.ids, d3.steps, d3.links, undefined, fresh.groups, j3)).rejects.toThrow();
		expect(j3.read()).toHaveLength(1);
		back = fresh.state() as Saved;
		expect(openSwitches(j3.read(), back.steps)).toEqual([]);
		expect(fresh.calls.length).toBe(0);
	});

	it('a read-only load names the half-done switch and writes nothing', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const journal = storedSwitches(W, memory());
		const d = dying(server, 2);
		await expect(applyPlan(plan(st), st.saved, st.ids, d.steps, d.links, undefined, server.groups, journal)).rejects.toThrow();
		const back = server.state() as Saved;
		const calls = server.calls.length;
		// The page only asks which switches are open (for its notice); it never calls resumeSwitches when it can't edit.
		expect(openSwitches(journal.read(), back.steps).map((e) => e.from)).toEqual(['b']);
		expect(server.calls.length).toBe(calls);
		expect(journal.read()).toHaveLength(1);
	});
});

describe('a resume never changes or deletes what the person made (IMM-3261)', () => {
	afterEach(() => vi.unstubAllGlobals());

	/** Review switched to an approval, the page dying after `allowed` writes (1: the retire; 2: the create landed). */
	async function died(allowed: number, make: () => Server = () => workflowStepsServer(graph().steps, graph().links)) {
		const server = make();
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const storage = memory();
		const journal = storedSwitches(W, storage);
		const d = dying(server, allowed);
		await expect(applyPlan(plan(st), st.saved, st.ids, d.steps, d.links, undefined, server.groups, journal)).rejects.toThrow();
		return { server, storage, journal };
	}
	const apis = (server: Server) => ({ steps: server.steps, links: server.links, groups: server.groups });
	const settle = (w: Awaited<ReturnType<typeof died>>, current = () => true) => {
		const s = w.server.state();
		return settleSwitches(W, w.journal, apis(w.server), { steps: s.steps, groups: s.groups ?? [], editable: true }, current);
	};

	it('records the replacement id when the create lands, and none before', async () => {
		expect((await died(1)).journal.read()[0].created).toBeUndefined();
		const w = await died(2);
		const made = w.server.state().steps.find((s) => s.name === 'Review' && s.kind === 'approval')!;
		expect(w.journal.read()[0]).toMatchObject({ created: made.id, retired: 'Replaced: Review' });
	});

	it('a step the person made with the same name and kind is never adopted or patched; the entry is dropped with the notice, writing nothing', async () => {
		const w = await died(1);
		const mine = await w.server.steps.create({ name: 'Review', kind: 'approval', prompt: 'mine', answers: [{ label: 'Yes', condition: '' }, { label: 'No', condition: '' }] } as never);
		const back = w.server.state() as Saved;
		expect(openSwitches(w.journal.read(), back.steps)).toEqual([]);
		expect(conflictedSwitches(w.journal.read(), back.steps)).toHaveLength(1);
		const calls = w.server.calls.length;
		const r = await settle(w);
		expect(w.server.calls.length).toBe(calls);
		expect(r.unfinished).toBe(true);
		expect(w.server.state().steps.find((s) => s.id === mine.id)).toMatchObject({ prompt: 'mine' });
		expect(w.journal.read()).toEqual([]);
	});

	it('with no id recorded the create never landed: a new step is made even when the retire landed', async () => {
		const w = await died(1);
		await settle(w);
		const steps = w.server.state().steps;
		expect(steps.filter((s) => s.name === 'Review')).toHaveLength(1);
		expect(steps.some((s) => s.name.startsWith('Replaced: '))).toBe(false);
		expect(w.journal.read()).toEqual([]);
	});

	it('an adopted step the person edited is not overwritten, and the entry is dropped with the notice', async () => {
		const w = await died(2);
		const made = w.server.state().steps.find((s) => s.name === 'Review' && s.kind === 'approval')!;
		await w.server.steps.patch(made.id, { output_fields: [{ name: 'mine', label: 'Mine', type: 'text', description: '' }] } as never);
		const before = JSON.stringify(w.server.state().steps);
		const calls = w.server.calls.length;
		const r = await settle(w);
		expect(w.server.calls.length).toBe(calls);
		expect(JSON.stringify(w.server.state().steps)).toBe(before);
		expect(r).toEqual({ unfinished: true, attempted: false });
		expect(w.journal.read()).toEqual([]);
	});

	it('a step renamed by hand to start with "Replaced: " is not treated as retired', async () => {
		for (const allowed of [0, 1]) {
			const w = await died(allowed);
			const old = w.server.state().steps.find((s) => s.id === 'b')!;
			await w.server.steps.patch(old.id, { name: 'Replaced: by me' });
			const back = w.server.state() as Saved;
			expect(openSwitches(w.journal.read(), back.steps)).toEqual([]);
			const calls = w.server.calls.length;
			await settle(w);
			expect(w.server.calls.length).toBe(calls);
			expect(w.server.state().steps.find((s) => s.id === 'b')!.name).toBe('Replaced: by me');
			expect(w.journal.read()).toEqual([]);
		}
	});

	it('two concurrent resumes: only one writes (the journal claim, no Web Locks)', async () => {
		const clean = await died(2);
		await settle(clean);
		const want = snapshot(clean.server);
		const w = await died(2);
		const s = w.server.state();
		const run = () => settleSwitches(W, w.journal, apis(w.server), { steps: s.steps, groups: s.groups ?? [], editable: true }, () => true);
		const [a, b] = await Promise.all([run(), run()]);
		expect([a.attempted, b.attempted].sort()).toEqual([false, true]);
		expect(snapshot(w.server)).toEqual(want);
		expect(w.server.state().steps.filter((x) => x.name === 'Review')).toHaveLength(1);
		expect(storedSwitches(W, w.storage).claim!('someone', Date.now(), 1000)).toBe(true);
	});

	it('two concurrent resumes: with Web Locks, a lock that is not available skips the resume', async () => {
		let held = false;
		vi.stubGlobal('navigator', { locks: { request: async (_n: string, _o: unknown, cb: (l: object | null) => Promise<boolean>) => { if (held) return cb(null); held = true; try { return await cb({}); } finally { held = false; } } } });
		const w = await died(2);
		const s = w.server.state();
		const run = () => settleSwitches(W, w.journal, apis(w.server), { steps: s.steps, groups: s.groups ?? [], editable: true }, () => true);
		const [a, b] = await Promise.all([run(), run()]);
		expect([a.attempted, b.attempted].sort()).toEqual([false, true]);
		expect(w.server.state().steps.filter((x) => x.name === 'Review')).toHaveLength(1);
	});

	it('a claim that expired is taken over', () => {
		const j = storedSwitches(W, memory());
		expect(j.claim!('a', 1000, 500)).toBe(true);
		expect(j.claim!('b', 1200, 500)).toBe(false);
		expect(j.claim!('b', 1600, 500)).toBe(true);
	});

	it('a superseded load stops writing and keeps the entry', async () => {
		const w = await died(2);
		let live = true;
		const s = w.server.state();
		const writes = { n: 0 };
		const steps = new Proxy(w.server.steps, { get: (t, p, r) => (['create', 'patch', 'remove'].includes(String(p)) ? (...a: unknown[]) => ((live = false), writes.n++, (Reflect.get(t, p, r) as (...x: unknown[]) => unknown).apply(t, a)) : Reflect.get(t, p, r)) });
		const links = new Proxy(w.server.links, { get: (t, p, r) => (['set', 'remove'].includes(String(p)) ? (...a: unknown[]) => ((live = false), writes.n++, (Reflect.get(t, p, r) as (...x: unknown[]) => unknown).apply(t, a)) : Reflect.get(t, p, r)) });
		const r = await settleSwitches(W, w.journal, { steps, links, groups: w.server.groups }, { steps: s.steps, groups: s.groups ?? [], editable: true }, () => live);
		expect(writes.n).toBe(1);
		expect(r.unfinished).toBe(true);
		expect(w.journal.read()).toHaveLength(1);
	});

	it('an entry another tab added survives this page clearing its own', async () => {
		const w = await died(0);
		const mine = w.journal.read()[0];
		const theirs = { ...mine, from: 'other-step' };
		const s = w.server.state();
		let reads = 0;
		const journal = { ...w.journal, read: () => { const e = w.journal.read(); if (++reads === 1) w.journal.write([...e, theirs]); return e; } };
		await settleSwitches(W, journal, apis(w.server), { steps: s.steps, groups: s.groups ?? [], editable: true }, () => true);
		expect(w.journal.read()).toEqual([theirs]);
		removeSwitches(w.journal, ['nothing']);
		expect(w.journal.read()).toEqual([theirs]);
	});

	it('a partial split does not link the replacement twice', async () => {
		// Plan splits to Review and Test, which join before Ship.
		const make = () =>
			workflowStepsServer(
				[step('a', 'Plan', 0), step('b', 'Review', 1, { group_id: 'g1' }), step('d', 'Test', 2, { group_id: 'g1' }), step('j', 'Join: Group 1', 3, { kind: 'join', prompt: '' }), step('c', 'Ship', 4)],
				[link('l1', 'a', 'b'), link('l2', 'a', 'd'), link('l3', 'b', 'j'), link('l4', 'd', 'j'), link('l5', 'j', 'c')],
				[{ id: 'g1', label: 'Group 1' } as WorkflowGroup]
			);
		const w = await died(2, make);
		const made = w.server.state().steps.find((s) => s.name === 'Review' && s.kind === 'approval')!;
		// The page got as far as linking Plan to the replacement before it died.
		await w.server.links.set('a', null, made.id, true);
		await settle(w);
		const mid = w.server.state().links.filter((l) => l.from_step_id === 'a' && l.answer_id === null).map((l) => l.to_step_id);
		expect(mid.sort()).toEqual([made.id, 'd'].sort());
		expect(w.server.state().steps.some((s) => s.id === 'b')).toBe(false);
	});
});

// IMM-3261: a switch that is live in one tab (its plan holds the switch lock) is left alone by a load in another.
describe('a load in another tab leaves a live switch alone (IMM-3261)', () => {
	afterEach(() => vi.unstubAllGlobals());

	/** Web Locks as one browser has them: a named lock is held by one callback at a time; `ifAvailable` skips, else waits. */
	function webLocks() {
		const tails = new Map<string, Promise<unknown>>();
		const held = new Set<string>();
		return {
			request: async (name: string, o: { ifAvailable?: boolean }, cb: (l: object | null) => Promise<boolean>) => {
				if (o.ifAvailable && held.has(name)) return cb(null);
				const before = tails.get(name) ?? Promise.resolve();
				const mine = before.then(async () => {
					held.add(name);
					try {
						return await cb({});
					} finally {
						held.delete(name);
					}
				});
				tails.set(name, mine.catch(() => undefined));
				return mine;
			}
		};
	}

	/** Pauses the first call of `names` on the steps api until `open()`. */
	function gated(server: Server, names: string[]) {
		let open!: () => void;
		let reached!: () => void;
		const gate = new Promise<void>((r) => (open = r));
		const at = new Promise<void>((r) => (reached = r));
		let done = false;
		const steps = new Proxy(server.steps, {
			get(t, p, r) {
				const f = Reflect.get(t, p, r);
				if (typeof f !== 'function' || !names.includes(String(p))) return f;
				return async (...a: unknown[]) => {
					if (!done) {
						done = true;
						reached();
						await gate;
					}
					return f.apply(t, a);
				};
			}
		});
		return { steps, open, at };
	}

	for (const mode of ['navigator.locks', 'claim']) {
		for (const [label, pause] of [['never started', 'patch'], ['started', 'create']] as const) {
			it(`${mode}: tab B loads while tab A's plan is live (${label}): B neither resumes nor drops it; A's finish removes it`, async () => {
				if (mode === 'navigator.locks') vi.stubGlobal('navigator', { locks: webLocks() });
				const server = workflowStepsServer(graph().steps, graph().links);
				const st = open(server);
				edit(st, switchKind(st.flow, 'b', 'approval'));
				const storage = memory();
				const a = gated(server, [pause]);
				const planA = applyPlan(plan(st), st.saved, st.ids, a.steps, server.links, undefined, server.groups, storedSwitches(W, storage));
				await a.at;
				// Tab B loads: the server as it is now, the journal A wrote.
				const journalB = storedSwitches(W, storage);
				expect(journalB.read()).toHaveLength(1);
				const s = server.state();
				const writes = server.calls.length;
				const r = await settleSwitches(W, journalB, { steps: server.steps, links: server.links, groups: server.groups }, { steps: s.steps, groups: s.groups ?? [], editable: true }, () => true);
				expect(r.attempted).toBe(false);
				expect(server.calls.length).toBe(writes);
				expect(journalB.read()).toHaveLength(1);
				a.open();
				await planA;
				expect(journalB.read()).toEqual([]);
				expect(server.state().steps.filter((x) => x.name === 'Review')).toHaveLength(1);
				expect(review(server).kind).toBe('approval');
			});
		}
	}

	it('claim: a never-started entry whose owner holds an unexpired claim is not dropped, and an expired one is', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const storage = memory();
		const journal = storedSwitches(W, storage);
		journal.write([(plan(st).find((o) => o.op === 'create' && o.switching) as unknown as { switching: SwitchEntry }).switching]);
		expect(journal.claim!('tab-a', Date.now(), 30_000)).toBe(true);
		const s = server.state();
		const run = () => settleSwitches(W, storedSwitches(W, storage), { steps: server.steps, links: server.links, groups: server.groups }, { steps: s.steps, groups: s.groups ?? [], editable: true }, () => true);
		await run();
		expect(journal.read()).toHaveLength(1);
		journal.release!('tab-a');
		expect(journal.claim!('tab-a', Date.now() - 60_000, 30_000)).toBe(true);
		await run();
		expect(journal.read()).toEqual([]);
	});

	it('claim: the claim is renewed while a long plan goes, so it outlasts its ttl', async () => {
		vi.useFakeTimers();
		try {
			const server = workflowStepsServer(graph().steps, graph().links);
			const st = open(server);
			edit(st, switchKind(st.flow, 'b', 'approval'));
			const storage = memory();
			const a = gated(server, ['create']);
			const planA = applyPlan(plan(st), st.saved, st.ids, a.steps, server.links, undefined, server.groups, storedSwitches(W, storage));
			await vi.advanceTimersByTimeAsync(0);
			await a.at;
			await vi.advanceTimersByTimeAsync(100_000);
			expect(storedSwitches(W, storage).claim!('tab-b', Date.now(), 30_000)).toBe(false);
			a.open();
			await planA;
			expect(storedSwitches(W, storage).claim!('tab-b', Date.now(), 30_000)).toBe(true);
		} finally {
			vi.useRealTimers();
		}
	});
});
