import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	clampLeftWidth,
	LEFT_DEFAULT_WIDTH,
	LEFT_MAX_WIDTH,
	LEFT_SNAP_WIDTH,
	maxLeftWidth,
	OLD_MENU_KEYS,
	RAIL_WIDTH,
	shell,
	SHELL_KEY
} from './shell.svelte';

// IMM-2938: the shell's layout state: width, the snap to the rail, what is kept, and the phone's pane.
const stored = () => JSON.parse(localStorage.getItem(SHELL_KEY) ?? 'null');

beforeEach(() => {
	localStorage.clear();
	shell.load();
	shell.showPane('main');
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	shell.resize();
});

describe('the widths', () => {
	it('are the agreed defaults: 420 wide, 560 at most, a snap below 240, a 52px rail', () => {
		expect([LEFT_DEFAULT_WIDTH, LEFT_MAX_WIDTH, LEFT_SNAP_WIDTH, RAIL_WIDTH]).toEqual([420, 560, 240, 52]);
		expect(shell.width).toBe(420);
		expect(shell.collapsed).toBe(false);
		expect(shell.paneWidth).toBe(420);
	});

	it('clamps a width between the snap width and the maximum, and a non-number to the default', () => {
		expect(clampLeftWidth(300)).toBe(300);
		expect(clampLeftWidth(LEFT_SNAP_WIDTH - 1, 2000)).toBe(LEFT_SNAP_WIDTH);
		expect(clampLeftWidth(LEFT_MAX_WIDTH + 1, 2000)).toBe(LEFT_MAX_WIDTH);
		expect(clampLeftWidth(LEFT_MAX_WIDTH, 2000)).toBe(LEFT_MAX_WIDTH);
		expect(clampLeftWidth(300.6)).toBe(301);
		expect(clampLeftWidth(NaN)).toBe(LEFT_DEFAULT_WIDTH);
	});

	it('caps the maximum at 60% of the window, never above 560 and never below the snap width', () => {
		expect(maxLeftWidth(761)).toBe(456);
		expect(maxLeftWidth(3000)).toBe(560);
		expect(maxLeftWidth(100)).toBe(LEFT_SNAP_WIDTH);
	});

	it('re-caps on a window resize and gives the chosen width back when the window grows', () => {
		shell.set(560);
		expect(shell.effective).toBe(560);
		vi.stubGlobal('innerWidth', 761);
		shell.resize();
		expect(shell.effective).toBe(456);
		expect(shell.max).toBe(456);
		expect(shell.width).toBe(560);
		vi.stubGlobal('innerWidth', 1600);
		shell.resize();
		expect(shell.effective).toBe(560);
	});
});

describe('resizing and the rail', () => {
	it('sets and keeps a width in range', () => {
		shell.set(333);
		expect(shell.width).toBe(333);
		expect(shell.paneWidth).toBe(333);
		expect(stored()).toEqual({ width: 333, collapsed: false });
	});

	it('clamps a width above the maximum to the maximum', () => {
		shell.set(9999);
		expect(shell.width).toBe(LEFT_MAX_WIDTH);
		expect(stored().width).toBe(LEFT_MAX_WIDTH);
	});

	it('snaps to the rail below 240 and keeps the width it had', () => {
		shell.set(300);
		shell.set(LEFT_SNAP_WIDTH - 1);
		expect(shell.collapsed).toBe(true);
		expect(shell.paneWidth).toBe(RAIL_WIDTH);
		expect(shell.width).toBe(300);
		expect(stored()).toEqual({ width: 300, collapsed: true });
	});

	it('does not snap at exactly 240', () => {
		shell.set(LEFT_SNAP_WIDTH);
		expect(shell.collapsed).toBe(false);
		expect(shell.paneWidth).toBe(LEFT_SNAP_WIDTH);
	});

	it('opens again by dragging out, at the dragged width', () => {
		shell.set(100);
		expect(shell.collapsed).toBe(true);
		shell.set(380);
		expect(shell.collapsed).toBe(false);
		expect(shell.width).toBe(380);
	});

	it('collapses and expands at the width it had', () => {
		shell.set(350);
		shell.collapse();
		expect(shell.collapsed).toBe(true);
		expect(stored().collapsed).toBe(true);
		shell.expand();
		expect(shell.collapsed).toBe(false);
		expect(shell.paneWidth).toBe(350);
		expect(stored()).toEqual({ width: 350, collapsed: false });
	});

	it('restores a layout without storing it', () => {
		shell.set(300);
		localStorage.clear();
		shell.preview(100);
		shell.restore(300, false);
		expect(shell.collapsed).toBe(false);
		expect(shell.width).toBe(300);
		expect(localStorage.getItem(SHELL_KEY)).toBeNull();
	});

	it('shows a preview without keeping it', () => {
		shell.preview(333);
		expect(shell.width).toBe(333);
		expect(localStorage.getItem(SHELL_KEY)).toBeNull();
		shell.preview(10);
		expect(shell.collapsed).toBe(true);
		expect(localStorage.getItem(SHELL_KEY)).toBeNull();
	});
});

describe('what is kept', () => {
	it('reads the stored layout back, clamped', () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 500, collapsed: true }));
		shell.load();
		expect(shell.width).toBe(500);
		expect(shell.collapsed).toBe(true);
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 5000, collapsed: false }));
		shell.load();
		expect(shell.width).toBe(LEFT_MAX_WIDTH);
	});

	it('falls back to the defaults for garbage, a missing width and a non-boolean rail flag', () => {
		for (const raw of ['not json', '{}', '{"width":"wide","collapsed":"yes"}']) {
			localStorage.setItem(SHELL_KEY, raw);
			shell.load();
			expect(shell.width, raw).toBe(LEFT_DEFAULT_WIDTH);
			expect(shell.collapsed, raw).toBe(false);
		}
	});

	it('drops the keys of the sidebar it replaced', () => {
		for (const k of OLD_MENU_KEYS) localStorage.setItem(k, '1');
		shell.load();
		for (const k of OLD_MENU_KEYS) expect(localStorage.getItem(k), k).toBeNull();
	});

	it('survives a store that throws on read and on write', () => {
		vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		shell.load();
		expect(shell.width).toBe(LEFT_DEFAULT_WIDTH);
		expect(() => shell.set(300)).not.toThrow();
		expect(shell.width).toBe(300);
	});
});

describe('the phone pane', () => {
	it('shows one pane, chosen with showPane', () => {
		shell.showPane('left');
		expect(shell.pane).toBe('left');
		shell.showPane('main');
		expect(shell.pane).toBe('main');
	});
});
