import { tick } from 'svelte';

/**
 * The menu button pattern (ARIA APG), once (IMM-2808). AttachmentMenu, MessageActions (menu form), ChangeMenu and
 * TupleFilter each wrote this by hand and drifted; they now share it.
 *
 * It owns: open and close; roving focus over the items; ArrowDown and ArrowUp (with wrap), Home and End; Escape
 * (closes and returns focus to the trigger) and Tab (closes, focus goes where Tab takes it); a press outside; close on
 * scroll and on resize where asked; focus return; and placement (a measured position, a top-layer popover, scrolling
 * into view). Items are the elements in the menu with role `menuitem`, `menuitemradio` or `menuitemcheckbox`.
 *
 * Call it while a component initializes (it registers an effect). The component binds `trigger` and `menu` with
 * `bind:this`, sets `aria-expanded={m.open}`, `onkeydown={m.onTriggerKey}` on the trigger and
 * `onkeydown={m.onMenuKey}` on the menu element, and renders the menu under `{#if m.open}`.
 */
export type MenuFocus = 'first' | 'last' | 'current' | null;

export interface MenuButtonOptions {
	/** Which elements are items. Default: any menu item role. */
	itemSelector?: string;
	/** Close when anything scrolls outside the menu (a menu placed by measurement would be left behind). */
	closeOnScroll?: boolean;
	/** Close when the window resizes. */
	closeOnResize?: boolean;
	/** Show the menu in the top layer (a popover) where the browser has them. */
	popover?: boolean;
	/** Bring the opened menu into view (it opens inside a scroller that clips it). */
	scrollIntoView?: boolean;
	/** Place the menu once it is rendered, from the trigger's rect as measured before it opened. */
	place?: (menu: HTMLElement, trigger: DOMRect) => void;
	/** Return focus after a tick, to a trigger that is still in the document (the trigger may be re-rendered by then). */
	deferRefocus?: boolean;
	/** Each time the menu goes from closed to open, before it renders. */
	onOpen?: () => void;
	/** Each time it closes, by any route. */
	onClose?: () => void;
	/** Keys of the menu the helper does not own (a back step); return true when handled. Called before the helper's own. */
	onMenuKey?: (e: KeyboardEvent) => boolean;
}

const ITEMS = '[role="menuitem"],[role="menuitemradio"],[role="menuitemcheckbox"]';

export class MenuButton {
	open = $state(false);
	trigger: HTMLElement | undefined = $state();
	menu: HTMLElement | undefined = $state();
	readonly #o: MenuButtonOptions;

	constructor(options: MenuButtonOptions = {}) {
		this.#o = options;
		// Document listeners live while the menu is open.
		$effect(() => {
			if (!this.open) return;
			const down = (e: PointerEvent) => this.#outside(e);
			const scroll = (e: Event) => {
				if (!(e.target instanceof Node && this.menu?.contains(e.target))) this.close(false);
			};
			const resize = () => this.close(false);
			window.addEventListener('pointerdown', down);
			if (options.closeOnScroll) window.addEventListener('scroll', scroll, true);
			if (options.closeOnResize) window.addEventListener('resize', resize);
			return () => {
				window.removeEventListener('pointerdown', down);
				window.removeEventListener('scroll', scroll, true);
				window.removeEventListener('resize', resize);
			};
		});
	}

	items = (): HTMLElement[] => [...(this.menu?.querySelectorAll<HTMLElement>(this.#o.itemSelector ?? ITEMS) ?? [])];

	#current(all: HTMLElement[]): HTMLElement | undefined {
		return all.find((e) => e.getAttribute('aria-checked') === 'true') ?? all[0];
	}

	/** Focus an item by the same rule `show` uses: the checked one, else the first. */
	focusCurrent() {
		this.#current(this.items())?.focus();
	}

	/** Open (or move within the open menu) and focus an item. `from` names the trigger when there are several. */
	async show(focus: MenuFocus, from?: HTMLElement | null) {
		if (from) this.trigger = from;
		const wasOpen = this.open;
		if (!wasOpen) this.#o.onOpen?.();
		const rect = this.trigger?.getBoundingClientRect();
		this.open = true;
		await tick();
		const menu = this.menu;
		if (menu && rect && !wasOpen) this.#o.place?.(menu, rect);
		if (menu && this.#o.popover && typeof menu.showPopover === 'function' && !menu.matches(':popover-open')) menu.showPopover();
		// Absent in some test DOMs.
		if (this.#o.scrollIntoView) menu?.scrollIntoView?.({ block: 'nearest' });
		const all = this.items();
		if (focus === 'first') all[0]?.focus();
		else if (focus === 'last') all[all.length - 1]?.focus();
		else if (focus === 'current') this.#current(all)?.focus();
		// No items yet (still loading): focus the menu itself so Escape and Tab work from the keyboard.
		if (focus && all.length === 0) menu?.focus();
	}

	close(refocus: boolean) {
		const was = this.open;
		this.open = false;
		if (was) this.#o.onClose?.();
		if (!refocus) return;
		if (this.#o.deferRefocus) {
			const t = this.trigger;
			void tick().then(() => (t?.isConnected ? t : null)?.focus());
		} else this.trigger?.focus();
	}

	/** The trigger's click: close if open, else open on `focus`. */
	toggle(focus: MenuFocus = 'first', from?: HTMLElement | null) {
		if (this.open) this.close(false);
		else void this.show(focus, from);
	}

	/** On the trigger: ArrowDown opens on the first item, ArrowUp on the last (or `down`/`up` when given). */
	onTriggerKey = (e: KeyboardEvent, down: MenuFocus = 'first', from?: HTMLElement | null) => {
		if (e.key === 'ArrowDown') {
			e.preventDefault();
			void this.show(down, from);
		} else if (e.key === 'ArrowUp') {
			e.preventDefault();
			void this.show('last', from);
		}
	};

	/** On the menu element. */
	onMenuKey = (e: KeyboardEvent) => {
		if (this.#o.onMenuKey?.(e)) return;
		const all = this.items();
		const i = all.indexOf(document.activeElement as HTMLElement);
		const go = (n: number) => {
			e.preventDefault();
			all[(n + all.length) % all.length]?.focus();
		};
		if (e.key === 'ArrowDown') go(i + 1);
		else if (e.key === 'ArrowUp') go(i - 1);
		else if (e.key === 'Home') go(0);
		else if (e.key === 'End') go(all.length - 1);
		else if (e.key === 'Escape') {
			e.preventDefault();
			this.close(true);
		} else if (e.key === 'Tab') this.close(false);
	};

	#outside(e: PointerEvent) {
		const t = e.target as Node | null;
		if (this.open && t && !this.menu?.contains(t) && !this.trigger?.contains(t)) this.close(false);
	}
}
