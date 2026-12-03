import { describe, expect, it, vi } from 'vitest';
import { nearBottom, NEAR_BOTTOM_PX, onEntryChange, scrollBehavior, StickToBottom, TAP_GRACE_MS, type Scroller, type ScrollMetrics } from './stickToBottom.svelte';

describe('nearBottom', () => {
	it('has a slack of a few px, not a line', () => expect(NEAR_BOTTOM_PX).toBe(12));
	it('is true at the bottom, within the slack, and false beyond it', () => {
		expect(nearBottom({ top: 900, client: 100, height: 1000 })).toBe(true);
		expect(nearBottom({ top: 900 - NEAR_BOTTOM_PX, client: 100, height: 1000 })).toBe(true);
		expect(nearBottom({ top: 900 - NEAR_BOTTOM_PX - 1, client: 100, height: 1000 })).toBe(false);
		expect(nearBottom({ top: 0, client: 100, height: 1000 })).toBe(false);
	});
	it('takes a slack of its own and counts a page shorter than the viewport as at the bottom', () => {
		expect(nearBottom({ top: 0, client: 100, height: 1000 }, 900)).toBe(true);
		expect(nearBottom({ top: 0, client: 800, height: 300 })).toBe(true);
	});
});

describe('onEntryChange', () => {
	it('follows added entries when pinned, with nothing unseen', () => {
		expect(onEntryChange(true, 3, 5, 7)).toEqual({ follow: true, unseen: 0 });
	});
	it('does not follow an unchanged count when pinned', () => {
		expect(onEntryChange(true, 3, 3, 0)).toEqual({ follow: false, unseen: 0 });
	});
	it('leaves the reader alone and counts the new entries when not pinned', () => {
		expect(onEntryChange(false, 3, 5, 1)).toEqual({ follow: false, unseen: 3 });
	});
	it('never lowers or raises the count when entries shrink', () => {
		expect(onEntryChange(false, 5, 2, 4)).toEqual({ follow: false, unseen: 4 });
		expect(onEntryChange(true, 5, 2, 4)).toEqual({ follow: false, unseen: 0 });
	});
});

describe('scrollBehavior', () => {
	it('is smooth unless reduced motion is asked for', () => {
		expect(scrollBehavior(false)).toBe('smooth');
		expect(scrollBehavior(true)).toBe('auto');
	});
});

function fake(m: ScrollMetrics, reduced = false) {
	const state = { m, calls: [] as ScrollBehavior[] };
	const scroller: Scroller = {
		metrics: () => state.m,
		scrollToBottom: (b) => {
			state.calls.push(b);
			state.m = { ...state.m, top: state.m.height - state.m.client };
		},
		reducedMotion: () => reduced
	};
	return { state, scroller };
}

describe('StickToBottom', () => {
	it('reset starts at the bottom, instantly, and clears the unseen count', () => {
		const f = fake({ top: 0, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.unseen = 4;
		s.pinned = false;
		s.reset(10);
		expect(f.state.calls).toEqual(['auto']);
		expect(s.pinned).toBe(true);
		expect(s.unseen).toBe(0);
	});

	it('follows new entries while at the bottom', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(2);
		f.state.calls.length = 0;
		s.entries(3);
		expect(f.state.calls).toEqual(['auto']);
	});

	it('does not move a reader who scrolled up, and counts what they missed', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(2);
		f.state.calls.length = 0;
		f.state.m = { top: 100, client: 100, height: 1000 };
		s.scrolled();
		expect(s.pinned).toBe(false);
		s.entries(3);
		s.entries(5);
		expect(f.state.calls).toEqual([]);
		expect(s.unseen).toBe(3);
	});

	it('pins again, and clears the count, when the reader scrolls back to the bottom', () => {
		const f = fake({ top: 100, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(0);
		f.state.m = { top: 100, client: 100, height: 1000 };
		s.scrolled();
		s.entries(2);
		f.state.m = { top: 890, client: 100, height: 1000 };
		s.scrolled();
		expect(s.pinned).toBe(true);
		expect(s.unseen).toBe(0);
	});

	it('jump scrolls smoothly, pins and clears the count', () => {
		const f = fake({ top: 100, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(0);
		f.state.calls.length = 0;
		f.state.m = { top: 100, client: 100, height: 1000 };
		s.scrolled();
		s.entries(4);
		s.jump();
		expect(f.state.calls).toEqual(['smooth']);
		expect(s.pinned).toBe(true);
		expect(s.unseen).toBe(0);
	});

	it('jump does not scroll smoothly under reduced motion', () => {
		const f = fake({ top: 100, client: 100, height: 1000 }, true);
		const s = new StickToBottom(f.scroller);
		s.reset(0);
		f.state.calls.length = 0;
		s.jump();
		expect(f.state.calls).toEqual(['auto']);
	});

	it('ignores the scroll events of its own smooth jump until it arrives, but not once the reader interrupts', () => {
		const m0 = { top: 100, client: 100, height: 1000 };
		const scroller: Scroller = { metrics: vi.fn(() => m0), scrollToBottom: vi.fn(), reducedMotion: () => false };
		const s = new StickToBottom(scroller);
		s.jump();
		// Mid-flight: still far from the bottom.
		s.scrolled();
		expect(s.pinned).toBe(true);
		s.interrupted();
		s.scrolled();
		expect(s.pinned).toBe(false);
		s.jump();
		vi.mocked(scroller.metrics).mockReturnValue({ top: 900, client: 100, height: 1000 });
		s.scrolled();
		expect(s.pinned).toBe(true);
		// Settled: leaving the bottom now unpins.
		vi.mocked(scroller.metrics).mockReturnValue(m0);
		s.scrolled();
		expect(s.pinned).toBe(false);
	});

	it('any upward scroll by the reader unpins, even a few px from the bottom', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(1);
		f.state.m = { top: 895, client: 100, height: 1000 };
		s.scrolled();
		expect(s.pinned).toBe(false);
		// Back down to the bottom pins again.
		f.state.m = { top: 900, client: 100, height: 1000 };
		s.scrolled();
		expect(s.pinned).toBe(true);
	});

	it('an upward scroll right after following new entries still unpins', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(1);
		f.state.m = { top: 900, client: 100, height: 1100 };
		s.entries(2);
		f.state.m = { top: 995, client: 100, height: 1100 };
		s.scrolled();
		expect(s.pinned).toBe(false);
	});

	it('an upward scroll interrupts a settling jump', () => {
		const m = { top: 100, client: 100, height: 1000 };
		const scroller: Scroller = { metrics: vi.fn(() => m), scrollToBottom: vi.fn(), reducedMotion: () => false };
		const s = new StickToBottom(scroller);
		s.jump();
		vi.mocked(scroller.metrics).mockReturnValue({ top: 50, client: 100, height: 1000 });
		s.scrolled();
		expect(s.pinned).toBe(false);
	});

	it('a page that shrinks and clamps the position near the bottom does not unpin', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(1);
		f.state.m = { top: 850, client: 100, height: 950 };
		s.scrolled();
		expect(s.pinned).toBe(true);
	});

	it('a jump from the bottom does not wait for an arrival that has already happened', () => {
		const m = { top: 900, client: 100, height: 1000 };
		const scroller: Scroller = { metrics: vi.fn(() => m), scrollToBottom: vi.fn(), reducedMotion: () => false };
		const s = new StickToBottom(scroller);
		s.jump();
		vi.mocked(scroller.metrics).mockReturnValue({ top: 0, client: 100, height: 1000 });
		s.scrolled();
		expect(s.pinned).toBe(false);
	});
});

describe('StickToBottom.resized (IMM-2569)', () => {
	function pinnedAtBottom() {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(1);
		s.resized(800);
		f.state.calls.length = 0;
		return { f, s };
	}

	it('follows an entry growing in place while pinned, instantly', () => {
		const { f, s } = pinnedAtBottom();
		f.state.m = { top: 900, client: 100, height: 1100 };
		s.resized(900);
		expect(f.state.calls).toEqual(['auto']);
		// Still pinned: the follow is not mistaken for the reader leaving.
		s.scrolled();
		expect(s.pinned).toBe(true);
	});

	it('an upward scroll right after following growth still unpins, even a few px from the bottom', () => {
		const { f, s } = pinnedAtBottom();
		f.state.m = { top: 900, client: 100, height: 1100 };
		s.resized(900);
		f.state.m = { top: 995, client: 100, height: 1100 };
		s.scrolled();
		expect(s.pinned).toBe(false);
	});

	it('leaves a reader who scrolled up alone, and adds nothing to the unseen count', () => {
		const { f, s } = pinnedAtBottom();
		f.state.m = { top: 500, client: 100, height: 1000 };
		s.scrolled();
		s.resized(900);
		expect(f.state.calls).toEqual([]);
		expect(s.unseen).toBe(0);
	});

	it('does not scroll when the stream shrinks or keeps its height', () => {
		const { f, s } = pinnedAtBottom();
		s.resized(800);
		s.resized(700);
		expect(f.state.calls).toEqual([]);
	});

	it('the first measure, hiding under Files and showing again are not growth', () => {
		const f = fake({ top: 900, client: 100, height: 1000 });
		const s = new StickToBottom(f.scroller);
		s.reset(1);
		f.state.calls.length = 0;
		s.resized(800);
		s.resized(0);
		s.resized(800);
		expect(f.state.calls).toEqual([]);
		// Growth after showing again is followed.
		s.resized(900);
		expect(f.state.calls).toEqual(['auto']);
	});

	it('growth during a smooth jump ends the settling and lands at the bottom', () => {
		const m0 = { top: 100, client: 100, height: 1000 };
		const scroller: Scroller = { metrics: vi.fn(() => m0), scrollToBottom: vi.fn(), reducedMotion: () => false };
		const s = new StickToBottom(scroller);
		s.resized(800);
		s.jump();
		s.resized(900);
		expect(vi.mocked(scroller.scrollToBottom).mock.calls).toEqual([['smooth'], ['auto']]);
		// No longer settling: a scroll event far from the bottom now unpins.
		vi.mocked(scroller.metrics).mockReturnValue({ top: 100, client: 100, height: 1100 });
		s.scrolled();
		expect(s.pinned).toBe(false);
	});

	it('a card the reader opens is left in view, and unpins them when it runs past the bottom', () => {
		const { f, s } = pinnedAtBottom();
		s.tapped(1000);
		// The card's body now ends below the viewport.
		f.state.m = { top: 900, client: 100, height: 1300 };
		s.resized(1100, 1000 + TAP_GRACE_MS);
		expect(f.state.calls).toEqual([]);
		expect(s.pinned).toBe(false);
	});

	it('a card the reader opens that still ends at the bottom keeps them pinned', () => {
		const { f, s } = pinnedAtBottom();
		s.tapped(1000);
		f.state.m = { top: 900, client: 100, height: 1000 + NEAR_BOTTOM_PX };
		s.resized(800 + NEAR_BOTTOM_PX, 1100);
		expect(f.state.calls).toEqual([]);
		expect(s.pinned).toBe(true);
	});

	it('growth after the tap grace is news again and is followed', () => {
		const { f, s } = pinnedAtBottom();
		s.tapped(1000);
		f.state.m = { top: 900, client: 100, height: 1100 };
		s.resized(900, 1000 + TAP_GRACE_MS + 1);
		expect(f.state.calls).toEqual(['auto']);
		expect(s.pinned).toBe(true);
	});

	it('a new session forgets the last tap and the last height', () => {
		const { f, s } = pinnedAtBottom();
		s.tapped(Date.now());
		s.reset(1);
		f.state.calls.length = 0;
		// The first measure after reset is not growth, even though the old stream was shorter.
		s.resized(900);
		expect(f.state.calls).toEqual([]);
		s.resized(1000);
		expect(f.state.calls).toEqual(['auto']);
	});
});
