import { beforeEach, describe, expect, it } from 'vitest';
import { COLLAPSED_H, COLLAPSED_W, GROUP_HEAD, GROUP_PAD, collapsedBox, groupBox, groupNodeID, isGroupNodeID, loadCollapsed, regroup, saveCollapsed } from './workflowGroups';
import type { Rect } from './workflowCanvas';

const r = (x: number, y: number, w = 100, h = 100): Rect => ({ x, y, w, h });

describe('groupBox', () => {
	it('is nothing for a group with no members', () => {
		expect(groupBox([])).toBeNull();
	});
	it('wraps the members with padding and a head above', () => {
		expect(groupBox([r(0, 0), r(300, 200)])).toEqual({ x: -GROUP_PAD, y: -GROUP_PAD - GROUP_HEAD, w: 400 + GROUP_PAD * 2, h: 300 + GROUP_PAD * 2 + GROUP_HEAD });
	});
	it('collapses to one small box at the expanded box’s top left', () => {
		const b = groupBox([r(10, 10)])!;
		expect(collapsedBox(b)).toEqual({ x: b.x, y: b.y, w: COLLAPSED_W, h: COLLAPSED_H });
	});
});

describe('regroup', () => {
	const g1 = { id: 'g1', others: [r(0, 0), r(200, 0)] };
	const g2 = { id: 'g2', others: [r(1000, 0)] };
	it('puts a card dropped inside a group’s box into it', () => {
		expect(regroup({ x: 100, y: 50 }, null, [g1, g2])).toEqual({ change: true, group: 'g1' });
	});
	it('keeps a card that stays inside its own group', () => {
		expect(regroup({ x: 100, y: 50 }, 'g1', [g1, g2])).toEqual({ change: false, group: 'g1' });
	});
	it('moves a card from one group to another it was dropped into', () => {
		expect(regroup({ x: 1050, y: 50 }, 'g1', [g1, g2])).toEqual({ change: true, group: 'g2' });
	});
	it('takes a card dropped outside every box out of its group, so it can be dragged out', () => {
		expect(regroup({ x: 600, y: 600 }, 'g1', [g1, g2])).toEqual({ change: true, group: null });
	});
	it('leaves a card that was in no group and is dropped on empty canvas alone', () => {
		expect(regroup({ x: 600, y: 600 }, null, [g1, g2])).toEqual({ change: false, group: null });
	});
	it('keeps the only card of a group in it, since the box has nothing left to be dropped out of', () => {
		expect(regroup({ x: 600, y: 600 }, 'solo', [{ id: 'solo', others: [] }, g1])).toEqual({ change: false, group: 'solo' });
	});
	it('prefers the smaller box where two overlap', () => {
		const big = { id: 'big', others: [r(0, 0, 1000, 1000)] };
		const small = { id: 'small', others: [r(100, 100, 50, 50)] };
		expect(regroup({ x: 120, y: 120 }, null, [big, small]).group).toBe('small');
	});
	it('ignores a group that is not drawn expanded (it is not in the list)', () => {
		expect(regroup({ x: 100, y: 50 }, null, [g2])).toEqual({ change: false, group: null });
	});
});

describe('collapsed groups kept in the browser', () => {
	beforeEach(() => localStorage.clear());
	it('round-trips per workflow', () => {
		saveCollapsed('w1', new Set(['a', 'b']));
		expect([...loadCollapsed('w1')].sort()).toEqual(['a', 'b']);
		expect(loadCollapsed('w2').size).toBe(0);
	});
	it('forgets the key when nothing is collapsed', () => {
		saveCollapsed('w1', new Set(['a']));
		saveCollapsed('w1', new Set());
		expect(localStorage.length).toBe(0);
	});
	it('reads junk as nothing collapsed', () => {
		localStorage.setItem('huddle.workflow-groups-collapsed.w1', '{not json');
		expect(loadCollapsed('w1').size).toBe(0);
		localStorage.setItem('huddle.workflow-groups-collapsed.w1', '[1,"x"]');
		expect([...loadCollapsed('w1')]).toEqual(['x']);
	});
});

describe('group node ids', () => {
	it('are recognised and cannot clash with a step id', () => {
		expect(isGroupNodeID(groupNodeID('abc'))).toBe(true);
		expect(isGroupNodeID('11111111-1111-4111-8111-111111111111')).toBe(false);
	});
});
