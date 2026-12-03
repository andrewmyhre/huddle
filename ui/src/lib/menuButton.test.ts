import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import Harness from './testing/MenuButtonHarness.svelte';

afterEach(cleanup);

const trigger = () => screen.getByTestId('trigger');
const menu = () => screen.queryByRole('menu');
const key = (el: Element, k: string) => fireEvent.keyDown(el, { key: k });
const open = async () => {
	await fireEvent.click(trigger());
	await waitFor(() => expect(menu()).not.toBeNull());
};
const focused = () => document.activeElement?.textContent;

describe('opening and closing', () => {
	it('a click on the trigger opens it on the first item, and a second click closes it', async () => {
		render(Harness);
		expect(trigger().getAttribute('aria-expanded')).toBe('false');
		await open();
		expect(trigger().getAttribute('aria-expanded')).toBe('true');
		await waitFor(() => expect(focused()).toBe('One'));
		await fireEvent.click(trigger());
		expect(menu()).toBeNull();
		expect(trigger().getAttribute('aria-expanded')).toBe('false');
	});

	it('ArrowDown on the trigger opens on the first item, ArrowUp on the last', async () => {
		render(Harness);
		await key(trigger(), 'ArrowDown');
		await waitFor(() => expect(focused()).toBe('One'));
		await key(menu()!, 'Escape');
		await key(trigger(), 'ArrowUp');
		await waitFor(() => expect(focused()).toBe('Three'));
	});

	it('other keys on the trigger do nothing', async () => {
		render(Harness);
		await key(trigger(), 'ArrowLeft');
		expect(menu()).toBeNull();
	});

	it('opens on the checked item when asked for the current one, else on the first', async () => {
		render(Harness, { radio: true, checked: 1, focus: 'current' });
		await open();
		await waitFor(() => expect(focused()).toBe('Two'));
		cleanup();
		render(Harness, { radio: true, checked: -1, focus: 'current' });
		await open();
		await waitFor(() => expect(focused()).toBe('One'));
	});

	it('opens with focus nowhere when asked for none', async () => {
		render(Harness, { focus: null });
		await open();
		expect(menu()!.contains(document.activeElement)).toBe(false);
	});

	it('an empty menu takes focus itself, so Escape still works from the keyboard', async () => {
		render(Harness, { items: [] });
		await open();
		await waitFor(() => expect(document.activeElement).toBe(menu()));
		await key(menu()!, 'Escape');
		expect(menu()).toBeNull();
		expect(document.activeElement).toBe(trigger());
	});
});

describe('roving focus', () => {
	it('arrows move and wrap, Home and End jump', async () => {
		render(Harness);
		await open();
		await waitFor(() => expect(focused()).toBe('One'));
		await key(menu()!, 'ArrowDown');
		expect(focused()).toBe('Two');
		await key(menu()!, 'ArrowDown');
		expect(focused()).toBe('Three');
		await key(menu()!, 'ArrowDown');
		expect(focused()).toBe('One');
		await key(menu()!, 'ArrowUp');
		expect(focused()).toBe('Three');
		await key(menu()!, 'Home');
		expect(focused()).toBe('One');
		await key(menu()!, 'End');
		expect(focused()).toBe('Three');
	});

	it('a handled arrow key does not scroll the page', async () => {
		render(Harness);
		await open();
		const notPrevented = await key(menu()!, 'ArrowDown');
		expect(notPrevented).toBe(false);
	});

	it('items are menuitem and menuitemradio alike', async () => {
		render(Harness, { radio: true, checked: 0 });
		await open();
		await key(menu()!, 'End');
		expect(focused()).toBe('Three');
		expect(screen.getAllByRole('menuitemradio').length).toBe(3);
	});

	it('a custom item selector limits what the arrows visit', async () => {
		render(Harness, { options: { itemSelector: 'button:not(:first-child)' } });
		await open();
		await key(menu()!, 'Home');
		expect(focused()).toBe('Two');
	});
});

describe('closing', () => {
	it('Escape closes and returns focus to the trigger', async () => {
		render(Harness);
		await open();
		await key(menu()!, 'Escape');
		expect(menu()).toBeNull();
		expect(document.activeElement).toBe(trigger());
	});

	it('Tab closes without taking focus back, and does not stop the browser moving it', async () => {
		render(Harness);
		await open();
		const notPrevented = await key(menu()!, 'Tab');
		expect(notPrevented).toBe(true);
		expect(menu()).toBeNull();
		expect(document.activeElement).not.toBe(trigger());
	});

	it('a press outside closes it and leaves focus alone; a press inside the menu or on the trigger does not close it', async () => {
		render(Harness);
		await open();
		await fireEvent.pointerDown(screen.getByText('Two'));
		expect(menu()).not.toBeNull();
		await fireEvent.pointerDown(menu()!);
		expect(menu()).not.toBeNull();
		await fireEvent.pointerDown(trigger());
		expect(menu()).not.toBeNull();
		screen.getByTestId('outside').focus();
		await fireEvent.pointerDown(screen.getByTestId('outside'));
		expect(menu()).toBeNull();
		expect(document.activeElement).toBe(screen.getByTestId('outside'));
	});

	it('adds and removes its window listeners in step: all three removed after close and after unmount, one of each per opening', async () => {
		const add = vi.spyOn(window, 'addEventListener');
		const remove = vi.spyOn(window, 'removeEventListener');
		const n = (spy: typeof add, type: string) => spy.mock.calls.filter((c) => c[0] === type).length;
		const types = ['pointerdown', 'scroll', 'resize'];
		try {
			const { unmount } = render(Harness, { options: { closeOnScroll: true, closeOnResize: true } });
			await open();
			for (const t of types) expect([t, n(add, t), n(remove, t)]).toEqual([t, 1, 0]);
			await key(menu()!, 'Escape');
			await waitFor(() => expect(n(remove, 'pointerdown')).toBe(1));
			for (const t of types) expect([t, n(add, t), n(remove, t)]).toEqual([t, 1, 1]);
			await open();
			for (const t of types) expect([t, n(add, t), n(remove, t)]).toEqual([t, 2, 1]);
			unmount();
			for (const t of types) expect([t, n(add, t), n(remove, t)]).toEqual([t, 2, 2]);
		} finally {
			add.mockRestore();
			remove.mockRestore();
		}
	});

	it('listens for presses only while open, and stops after it closes', async () => {
		const add = vi.spyOn(window, 'addEventListener');
		const remove = vi.spyOn(window, 'removeEventListener');
		render(Harness);
		const downs = (spy: typeof add) => spy.mock.calls.filter((c) => c[0] === 'pointerdown').length;
		expect(downs(add)).toBe(0);
		await open();
		expect(downs(add)).toBe(1);
		await key(menu()!, 'Escape');
		await waitFor(() => expect(downs(remove)).toBe(1));
		add.mockRestore();
		remove.mockRestore();
	});

	it('scroll and resize leave it open by default', async () => {
		render(Harness);
		await open();
		await fireEvent.scroll(document.body);
		await fireEvent(window, new Event('resize'));
		expect(menu()).not.toBeNull();
	});

	it('closeOnScroll closes on a scroll of the page or a container, not of the menu itself', async () => {
		render(Harness, { options: { closeOnScroll: true } });
		await open();
		await fireEvent.scroll(menu()!);
		await fireEvent.scroll(screen.getByText('Two'));
		expect(menu()).not.toBeNull();
		await fireEvent.scroll(document.body);
		expect(menu()).toBeNull();
	});

	it('closeOnResize closes on a resize', async () => {
		render(Harness, { options: { closeOnResize: true } });
		await open();
		await fireEvent(window, new Event('resize'));
		expect(menu()).toBeNull();
	});

	it('a close by scroll does not take focus back', async () => {
		render(Harness, { options: { closeOnScroll: true } });
		await open();
		await fireEvent.scroll(document.body);
		expect(document.activeElement).not.toBe(trigger());
	});

	it('refocus is immediate by default, and after a tick with deferRefocus', async () => {
		render(Harness);
		await open();
		const probe = screen.getByTestId('shut-probe');
		await fireEvent.click(probe);
		expect(probe.dataset.sync).toBe('true');
		cleanup();
		render(Harness, { options: { deferRefocus: true } });
		await open();
		const probe2 = screen.getByTestId('shut-probe');
		await fireEvent.click(probe2);
		expect(probe2.dataset.sync).toBe('false');
		await waitFor(() => expect(document.activeElement).toBe(trigger()));
	});
});

describe('callbacks and extra keys', () => {
	it('onOpen runs once per opening, not when focus moves within an open menu; onClose runs on every route', async () => {
		const onOpen = vi.fn();
		const onClose = vi.fn();
		render(Harness, { options: { onOpen, onClose, closeOnScroll: true } });
		await open();
		await key(menu()!, 'ArrowDown');
		expect(onOpen).toHaveBeenCalledTimes(1);
		await key(menu()!, 'Escape');
		expect(onClose).toHaveBeenCalledTimes(1);
		await open();
		expect(onOpen).toHaveBeenCalledTimes(2);
		await key(menu()!, 'Tab');
		await open();
		await fireEvent.scroll(document.body);
		await open();
		await fireEvent.pointerDown(screen.getByTestId('outside'));
		expect(onClose).toHaveBeenCalledTimes(4);
	});

	it('onClose does not run for a close of a menu that is not open', async () => {
		const onClose = vi.fn();
		render(Harness, { options: { onClose } });
		await fireEvent.click(screen.getByTestId('shut'));
		expect(onClose).not.toHaveBeenCalled();
	});

	it('opening again while open (another step, another trigger) does not run onOpen again, and moves focus', async () => {
		const onOpen = vi.fn();
		render(Harness, { options: { onOpen } });
		await open();
		await fireEvent.click(screen.getByTestId('again'));
		await waitFor(() => expect(focused()).toBe('Three'));
		expect(onOpen).toHaveBeenCalledTimes(1);
	});

	it('onMenuKey gets keys first: handled ones are not seen by the helper, others are', async () => {
		const onMenuKey = vi.fn((e: KeyboardEvent) => e.key === 'ArrowLeft' || e.key === 'Escape');
		render(Harness, { options: { onMenuKey } });
		await open();
		await key(menu()!, 'ArrowLeft');
		expect(onMenuKey).toHaveBeenCalled();
		await key(menu()!, 'Escape');
		expect(menu()).not.toBeNull();
		await key(menu()!, 'Tab');
		expect(menu()).toBeNull();
	});
});

describe('placement', () => {
	it('place gets the menu and the trigger rect measured before it opened', async () => {
		const place = vi.fn();
		render(Harness, { options: { place } });
		vi.spyOn(trigger(), 'getBoundingClientRect').mockReturnValue({ left: 12, top: 34 } as DOMRect);
		await open();
		await waitFor(() => expect(place).toHaveBeenCalledTimes(1));
		expect(place.mock.calls[0][0]).toBe(menu());
		expect((place.mock.calls[0][1] as DOMRect).left).toBe(12);
	});

	it('the popover option shows the menu in the top layer, once', async () => {
		const show = vi.fn();
		const proto = HTMLElement.prototype as unknown as Record<string, unknown>;
		const orig = proto.showPopover;
		proto.showPopover = show;
		try {
			render(Harness, { options: { popover: true } });
			await open();
			await waitFor(() => expect(show).toHaveBeenCalledTimes(1));
		} finally {
			proto.showPopover = orig;
		}
	});

	it('no popover without the option', async () => {
		const show = vi.fn();
		const proto = HTMLElement.prototype as unknown as Record<string, unknown>;
		const orig = proto.showPopover;
		proto.showPopover = show;
		try {
			render(Harness);
			await open();
			expect(show).not.toHaveBeenCalled();
		} finally {
			proto.showPopover = orig;
		}
	});

	it('scrollIntoView brings the opened menu into view, and only when asked', async () => {
		const spy = vi.fn();
		const orig = HTMLElement.prototype.scrollIntoView;
		HTMLElement.prototype.scrollIntoView = spy;
		try {
			render(Harness, { options: { scrollIntoView: true } });
			await open();
			await waitFor(() => expect(spy).toHaveBeenCalledWith({ block: 'nearest' }));
			cleanup();
			spy.mockClear();
			render(Harness);
			await open();
			expect(spy).not.toHaveBeenCalled();
		} finally {
			HTMLElement.prototype.scrollIntoView = orig;
		}
	});
});
