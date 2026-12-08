import { describe, expect, it } from 'vitest';
import { RECENT_ENDED, switcherSections } from './agentSwitcherList';

const at = (m: number) => new Date(Date.UTC(2026, 11, 8, 10, m)).toISOString();

describe('switcherSections (IMM-3115)', () => {
	it('lists live agents first in dispatch order, then the most recently ended, then folds the rest', () => {
		const agents = [
			{ id: 'e1', label: 'e1', status: 'stopped', endedAt: at(1) },
			{ id: 'l1', label: 'l1', status: 'running' },
			{ id: 'e2', label: 'e2', status: 'failed', endedAt: at(9) },
			{ id: 'w1', label: 'w1', status: 'idle' },
			{ id: 'e3', label: 'e3', status: 'stopped', endedAt: at(3) },
			{ id: 'e4', label: 'e4', status: 'stopped', endedAt: at(7) },
			{ id: 'q1', label: 'q1', status: 'queued' },
			{ id: 'e5', label: 'e5', status: 'stopped', endedAt: at(5) },
			{ id: 'i1', label: 'i1', status: 'interrupted' },
			{ id: 'e6', label: 'e6', status: 'stopped', endedAt: at(8) },
			{ id: 'e7', label: 'e7', status: 'stopped', endedAt: at(2) },
			{ id: 't1', label: 't1', status: '' }
		];
		const s = switcherSections(agents);
		expect(s.live.map((a) => a.id)).toEqual(['l1', 'w1', 'q1', 'i1', 't1']);
		expect(s.recent.map((a) => a.id)).toEqual(['e2', 'e6', 'e4', 'e5', 'e3']);
		expect(s.recent).toHaveLength(RECENT_ENDED);
		expect(s.older.map((a) => a.id)).toEqual(['e7', 'e1']);
	});

	it('counts an interrupted sub-agent as live: the server resumes it and never stamps an end', () => {
		const s = switcherSections([
			{ id: 'i', label: 'i', status: 'interrupted' },
			{ id: 's', label: 's', status: 'stopped', endedAt: at(1) }
		]);
		expect(s.live.map((a) => a.id)).toEqual(['i']);
		expect(s.recent.map((a) => a.id)).toEqual(['s']);
	});

	it('folds nothing with five or fewer ended, and puts an ended agent with no end time last', () => {
		const s = switcherSections([
			{ id: 'a', label: 'a', status: 'stopped' },
			{ id: 'b', label: 'b', status: 'stopped', endedAt: at(1) },
			{ id: 'c', label: 'c', status: 'failed' }
		]);
		expect(s.live).toEqual([]);
		expect(s.recent.map((a) => a.id)).toEqual(['b', 'c', 'a']);
		expect(s.older).toEqual([]);
	});
});
