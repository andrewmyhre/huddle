import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import FlowGraph from './FlowGraph.svelte';
import { IN_GROUP_HINT, OTHER_SCOPE_HINT } from './connect';
import type { Flow, Outcome, StepNode, Then } from './flow';

const out = (id: string, label: string | null, then?: Then): Outcome => ({ id, label, fields: [], ...(then ? { then } : {}) });
const node = (id: string, outcomes: Outcome[] = [], then?: Then): StepNode => ({ id, title: id[0].toUpperCase() + id.slice(1), prompt: '', outcomes, ...(then ? { then } : {}) });

/**
 * IMM-3251: Plan, Review (Approve on to Ship, Later next), a sequential group of Build and Test, a for-each over Plan's
 * list with X in its body, then Ship.
 */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [node('plan')] },
		{ id: 'row-2', steps: [node('review', [out('o-ok', 'Approve', { step: 'ship' }), out('o-later', 'Later')])] },
		{ id: 'row-3', mode: 'sequential', steps: [node('build'), node('test')] },
		{ id: 'row-4', steps: [], forEach: { stepId: 'plan', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-5', steps: [node('x')] }] } },
		{ id: 'row-6', steps: [node('ship')] }
	]
});

function graph(extra: Record<string, unknown> = {}) {
	const onthen = vi.fn();
	const onmove = vi.fn();
	const { rerender } = render(FlowGraph, { flow: flow(), onthen, onchange: vi.fn(), ondelete: vi.fn(), onmove, onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn(), ...extra });
	return { onthen, onmove, rerender };
}

const outputNode = (route: string) => document.querySelector<HTMLElement>(`[data-testid="output-node"][data-route="${route}"]`)!;
const cell = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;
const endOf = (scope: string) => document.querySelector<HTMLElement>(`[data-end="${scope}"]`)!;
const line = () => screen.queryByTestId('connect-line');

/** A mouse press on an element, a move onto another (far enough to be a drag), and the release there. */
const down = (el: Element, x = 100, y = 100) => fireEvent.pointerDown(el, { clientX: x, clientY: y, button: 0, pointerType: 'mouse' });
const moveTo = (el: Element, x = 100, y = 200) => fireEvent.pointerMove(el, { clientX: x, clientY: y, buttons: 1, pointerType: 'mouse' });
const upOn = (el: Element, x = 100, y = 200) => fireEvent.pointerUp(el, { clientX: x, clientY: y, pointerType: 'mouse' });

describe('End nodes (IMM-3251)', () => {
	afterEach(cleanup);

	it('draws an End node, like Start, at the bottom of the graph and of each for-each body, after its add buttons', () => {
		graph();
		const ends = screen.getAllByTestId('flow-end');
		// IMM-3276: a body's end is the for-each's exit pip, not an End node.
		expect(ends.map((e) => [e.textContent?.trim(), e.querySelector<HTMLElement>('[data-end]')?.dataset.end])).toEqual([
			['', 'row-4'],
			['End', '']
		]);
		// The top level's is its last item, after its add buttons; a body's is its body's last.
		const top = screen.getByRole('list', { name: 'Workflow steps' });
		expect(top.lastElementChild).toBe(ends[1]);
		expect(ends[1].previousElementSibling?.classList.contains('add-item')).toBe(true);
		expect(ends[0].parentElement?.lastElementChild).toBe(ends[0]);
		expect(ends[0].querySelector('.start.end')).not.toBeNull();
	});

	it('IMM-3276: draws a body\'s end as the for-each exit pip, named Item done, and the top level\'s as End', () => {
		graph();
		const pip = endOf('row-4');
		expect(pip.classList.contains('exit')).toBe(true);
		expect(pip.getAttribute('aria-label')).toMatch(/^Item done: /);
		expect(pip.getAttribute('title')).toMatch(/^Item done: /);
		expect(within(cell('x').closest('.nested') as HTMLElement).queryByText('End')).toBeNull();
		expect(endOf('').textContent).toBe('End');
		expect(endOf('').classList.contains('exit')).toBe(false);
	});

	it('IMM-3276: the end item in a body has the exit layout class (on the frame border, no arrowhead), the top level\'s does not', () => {
		// Where it sits (the negative margin, the pip's centre on the border and the frame's centre line) is CSS, which jsdom
		// does not lay out, so only the classes and the shift variable that select it are checked.
		graph();
		const items = screen.getAllByTestId('flow-end');
		expect(items[0].classList.contains('exit')).toBe(true);
		expect(items[0].style.getPropertyValue('--exit-shift')).toMatch(/px$/);
		expect(items[1].classList.contains('exit')).toBe(false);
		expect(items[1].style.getPropertyValue('--exit-shift')).toBe('');
	});

	it('IMM-3276: the connect banner says Item done for a body output and End for a top-level one', async () => {
		const f = flow();
		f.rows[3].forEach!.body![0].steps[0] = node('x', [out('o-x', 'Done')]);
		graph({ flow: f });
		for (const [route, word] of [['x:o-x', 'Item done'], ['review:o-later', 'End']] as const) {
			await fireEvent.pointerDown(outputNode(route), { pointerType: 'touch', button: 0 });
			await fireEvent.click(outputNode(route));
			await fireEvent.click(screen.getByRole('menuitem', { name: 'Choose on the graph' }));
			await fireEvent.click(screen.getAllByTestId('flow-node')[0]);
			expect(screen.getByTestId('connect-banner').textContent).toContain(`Tap a highlighted step or ${word}, or Cancel.`);
			await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		}
	});

	it('IMM-3276: a body output routed to the end says Item done, the top level\'s says End', () => {
		const f = flow();
		f.rows[1].steps[0] = node('review', [out('o-ok', 'Approve', 'end')]);
		f.rows[3].forEach!.body![0].steps[0] = node('x', [out('o-x', 'Done', 'end')]);
		graph({ flow: f });
		expect(outputNode('x:o-x').getAttribute('aria-label')).toContain('finishes the item');
		expect(outputNode('review:o-ok').getAttribute('aria-label')).toContain('ends the run');
	});

	it('draws End read-only too, and marks it in run mode when the latest run ended there', () => {
		const f = flow();
		f.rows[1].steps[0] = node('review', [out('o-ok', 'Approve', 'end'), out('o-later', 'Later')]);
		graph({ flow: f, readonly: true });
		expect(screen.getAllByTestId('flow-end')).toHaveLength(2);
		expect(endOf('').hasAttribute('data-taken')).toBe(false);
	});
});

describe('dragging an output to connect it (IMM-3251)', () => {
	afterEach(cleanup);

	it('drags a connector from the node, highlights the targets it may take, and sets the one it is dropped on', async () => {
		const { onthen } = graph();
		await down(outputNode('review:o-later'));
		// Not yet a drag: nothing drawn until the pointer moves past the threshold.
		expect(line()).toBeNull();
		await moveTo(cell('ship'));
		expect(line()).not.toBeNull();
		expect(line()!.dataset.state).toBe('ok');
		// The source is drawn pressed; Ship, under the pointer, firmly; every other target it may take outlined.
		expect(outputNode('review:o-later').hasAttribute('data-connecting')).toBe(true);
		expect(cell('ship').dataset.connect).toBe('over');
		expect(['plan', 'review', 'build'].map((id) => cell(id).dataset.connect)).toEqual(['ok', 'ok', 'ok']);
		expect(document.querySelector<HTMLElement>('[data-row-id="row-4"]')!.dataset.connect).toBe('ok');
		expect(endOf('').dataset.connect).toBe('ok');
		// Not a step inside a group, another scope's step or End.
		expect(cell('test').dataset.connect).toBeUndefined();
		expect(cell('x').dataset.connect).toBeUndefined();
		expect(endOf('row-4').dataset.connect).toBeUndefined();

		await upOn(cell('ship'));
		expect(onthen).toHaveBeenCalledTimes(1);
		expect(onthen).toHaveBeenCalledWith('review', 'o-later', { step: 'ship' });
		expect(line()).toBeNull();
		expect(cell('ship').dataset.connect).toBeUndefined();
		// Said in the live region.
		expect(screen.getByTestId('connect-announce').textContent).toBe('Output Later now goes to Ship');
	});

	it('opens the node’s menu on a click that moves less than the threshold, and swallows the click after a drag', async () => {
		const { onthen } = graph();
		const n = outputNode('review:o-later');
		await down(n, 100, 100);
		await fireEvent.pointerMove(n, { clientX: 103, clientY: 102, buttons: 1, pointerType: 'mouse' });
		expect(line()).toBeNull();
		await upOn(n, 103, 102);
		await fireEvent.click(n);
		expect(screen.getByRole('menu', { name: 'Where Output Later goes' })).not.toBeNull();
		expect(onthen).not.toHaveBeenCalled();
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });

		// A drag dropped on a target: the click that follows it does not open the menu.
		await down(n);
		await moveTo(cell('plan'));
		await upOn(cell('plan'));
		await fireEvent.click(n);
		expect(screen.queryByRole('menu')).toBeNull();
		expect(onthen).toHaveBeenCalledWith('review', 'o-later', { loop: 'plan' });
	});

	it('refuses a target it may not take, saying why, and sets nothing when dropped there', async () => {
		const { onthen } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(cell('test'));
		expect(cell('test').dataset.connect).toBe('no');
		expect(line()!.dataset.state).toBe('no');
		expect(screen.getByTestId('connect-hint').textContent).toBe(IN_GROUP_HINT);
		await moveTo(cell('x'));
		expect(screen.getByTestId('connect-hint').textContent).toBe(OTHER_SCOPE_HINT);
		await upOn(cell('x'));
		expect(onthen).not.toHaveBeenCalled();
		expect(screen.queryByTestId('connect-hint')).toBeNull();
	});

	it('cancels on Escape, and on a drop away from any target', async () => {
		const { onthen } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		await fireEvent.keyDown(window, { key: 'Escape' });
		expect(line()).toBeNull();
		await upOn(cell('ship'));
		expect(onthen).not.toHaveBeenCalled();

		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		await upOn(document.body);
		expect(onthen).not.toHaveBeenCalled();
		expect(line()).toBeNull();
	});

	it('ends the run when dropped on End, and resets to Next when dropped on the step it goes to anyway', async () => {
		const { onthen } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(endOf(''));
		expect(endOf('').dataset.connect).toBe('over');
		await upOn(endOf(''));
		expect(onthen).toHaveBeenLastCalledWith('review', 'o-later', 'end');
		expect(screen.getByTestId('connect-announce').textContent).toBe('Output Later now ends the run');

		// Approve jumps to Ship; Build is the next step, so dropping there sets Next.
		await down(outputNode('review:o-ok'));
		await moveTo(cell('build'));
		await upOn(cell('build'));
		expect(onthen).toHaveBeenLastCalledWith('review', 'o-ok', 'next');
		// The target it has already: nothing to set.
		await down(outputNode('review:o-ok'));
		await moveTo(cell('ship'));
		await upOn(cell('ship'));
		expect(onthen).toHaveBeenCalledTimes(2);
	});

	it('connects by tapping on a touch screen: the menu’s Choose on the graph, a banner, then a tap on the target', async () => {
		const { onthen } = graph();
		const n = outputNode('review:o-later');
		await fireEvent.pointerDown(n, { pointerType: 'touch', button: 0 });
		// A touch never drags.
		await fireEvent.pointerMove(cell('ship'), { clientX: 300, clientY: 300, pointerType: 'touch' });
		expect(line()).toBeNull();
		await fireEvent.click(n);
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Choose on the graph' }));
		const banner = screen.getByTestId('connect-banner');
		expect(banner.textContent).toContain('Choose where Output Later goes');
		expect(cell('ship').dataset.connect).toBe('ok');
		// A tap on a target it may not take says why, and stays; a tap on nothing says what to do.
		await fireEvent.click(cell('test'));
		expect(banner.textContent).toContain(IN_GROUP_HINT);
		await fireEvent.click(screen.getAllByTestId('flow-node')[0]);
		expect(banner.textContent).toContain('Tap a highlighted step or End, or Cancel.');
		expect(onthen).not.toHaveBeenCalled();
		await fireEvent.click(cell('ship'));
		expect(onthen).toHaveBeenCalledWith('review', 'o-later', { step: 'ship' });
		expect(screen.queryByTestId('connect-banner')).toBeNull();

		// Cancel leaves it as it was; its button is 44px to touch (the touch token).
		await fireEvent.pointerDown(n, { pointerType: 'touch', button: 0 });
		await fireEvent.click(n);
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Choose on the graph' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByTestId('connect-banner')).toBeNull();
		expect(onthen).toHaveBeenCalledTimes(1);
	});

	it('offers Choose on the graph only to a touch, so a mouse’s and a keyboard’s menu is as before', async () => {
		graph();
		await fireEvent.click(outputNode('review:o-later'));
		expect(screen.queryByRole('menuitem', { name: 'Choose on the graph' })).toBeNull();
		expect(screen.getAllByRole('menuitemradio').length).toBeGreaterThan(2);
	});

	it('does not drag read-only (run mode)', async () => {
		const { onthen } = graph({ readonly: true });
		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		expect(line()).toBeNull();
		await upOn(cell('ship'));
		expect(onthen).not.toHaveBeenCalled();
	});

	it('does not drag the card from its output node, and still drags the card from the card', async () => {
		const { onmove } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		expect(document.querySelector('div.ghost')).toBeNull();
		await fireEvent.keyDown(window, { key: 'Escape' });
		// A press on the card's body, then a move: the card's drag, with its ghost.
		await fireEvent.pointerDown(cell('review'), { clientX: 100, clientY: 100, button: 0, pointerType: 'mouse' });
		await fireEvent.pointerMove(window, { clientX: 100, clientY: 160, buttons: 1, pointerType: 'mouse' });
		expect(document.querySelector('div.ghost')).not.toBeNull();
		expect(line()).toBeNull();
		await fireEvent.keyDown(window, { key: 'Escape' });
		expect(onmove).not.toHaveBeenCalled();
	});
});

describe('a connect or card drag that loses its pointer (IMM-3251)', () => {
	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
	});

	/** Opens tap mode on Review's Later from its menu, as a touch does. */
	async function chooseOnGraph() {
		const n = outputNode('review:o-later');
		await fireEvent.pointerDown(n, { pointerType: 'touch', button: 0 });
		await fireEvent.click(n);
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Choose on the graph' }));
	}

	it('stops a drag on a move with the button up (its release was lost), and a card drag too', async () => {
		const { onthen, onmove } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		expect(line()).not.toBeNull();
		await fireEvent.pointerMove(cell('ship'), { clientX: 100, clientY: 210, buttons: 0, pointerType: 'mouse' });
		expect(line()).toBeNull();
		expect(cell('ship').dataset.connect).toBeUndefined();
		await upOn(cell('ship'));
		expect(onthen).not.toHaveBeenCalled();

		await fireEvent.pointerDown(cell('review'), { clientX: 100, clientY: 100, button: 0, pointerType: 'mouse' });
		await fireEvent.pointerMove(window, { clientX: 100, clientY: 160, buttons: 1, pointerType: 'mouse' });
		expect(document.querySelector('div.ghost')).not.toBeNull();
		await fireEvent.pointerMove(window, { clientX: 100, clientY: 170, buttons: 0, pointerType: 'mouse' });
		expect(document.querySelector('div.ghost')).toBeNull();
		expect(onmove).not.toHaveBeenCalled();
	});

	it('ignores another pointer’s moves and ups', async () => {
		const { onthen } = graph();
		await fireEvent.pointerDown(outputNode('review:o-later'), { clientX: 100, clientY: 100, button: 0, pointerId: 1, pointerType: 'mouse' });
		await fireEvent.pointerMove(cell('ship'), { clientX: 100, clientY: 200, buttons: 1, pointerId: 1, pointerType: 'mouse' });
		await fireEvent.pointerMove(cell('plan'), { clientX: 100, clientY: 20, buttons: 0, pointerId: 2, pointerType: 'mouse' });
		await fireEvent.pointerUp(cell('plan'), { clientX: 100, clientY: 20, pointerId: 2, pointerType: 'mouse' });
		expect(line()).not.toBeNull();
		expect(cell('ship').dataset.connect).toBe('over');
		expect(onthen).not.toHaveBeenCalled();
		await fireEvent.pointerUp(cell('ship'), { clientX: 100, clientY: 200, pointerId: 1, pointerType: 'mouse' });
		expect(onthen).toHaveBeenCalledWith('review', 'o-later', { step: 'ship' });
	});

	it('cancels a drag, a card drag and tap mode when the window loses focus', async () => {
		const { onthen, onmove } = graph();
		await down(outputNode('review:o-later'));
		await moveTo(cell('ship'));
		await fireEvent.blur(window);
		expect(line()).toBeNull();
		await upOn(cell('ship'));
		expect(onthen).not.toHaveBeenCalled();

		await fireEvent.pointerDown(cell('review'), { clientX: 100, clientY: 100, button: 0, pointerType: 'mouse' });
		await fireEvent.pointerMove(window, { clientX: 100, clientY: 160, buttons: 1, pointerType: 'mouse' });
		await fireEvent.blur(window);
		expect(document.querySelector('div.ghost')).toBeNull();
		expect(onmove).not.toHaveBeenCalled();
		// The card drag's end swallows a click until the next task.
		await new Promise((r) => setTimeout(r, 0));

		await chooseOnGraph();
		await fireEvent.blur(window);
		expect(screen.queryByTestId('connect-banner')).toBeNull();
	});

	it('cancels tap mode when the flow changes (an undo, say), so a tap never sets a stale target', async () => {
		const { onthen, rerender } = graph();
		await chooseOnGraph();
		expect(screen.getByTestId('connect-banner')).not.toBeNull();
		const f = flow();
		f.rows.splice(2, 1);
		await rerender({ flow: f });
		expect(screen.queryByTestId('connect-banner')).toBeNull();
		await fireEvent.click(cell('ship'));
		expect(onthen).not.toHaveBeenCalled();
	});

	it('cancels tap mode on a tap outside the graph, and leaves that tap alone', async () => {
		const { onthen } = graph();
		await chooseOnGraph();
		expect(screen.getByTestId('connect-banner').textContent).toContain('A tap anywhere else cancels.');
		const outside = document.createElement('button');
		const clicked = vi.fn();
		outside.addEventListener('click', clicked);
		document.body.append(outside);
		await fireEvent.click(outside);
		expect(clicked).toHaveBeenCalledTimes(1);
		expect(screen.queryByTestId('connect-banner')).toBeNull();
		expect(onthen).not.toHaveBeenCalled();
		outside.remove();
	});

	it('finds a pen’s target at its point, not the node its events go to', async () => {
		const { onthen } = graph();
		const n = outputNode('review:o-later');
		vi.spyOn(document, 'elementFromPoint').mockImplementation(() => cell('ship'));
		await fireEvent.pointerDown(n, { clientX: 100, clientY: 100, button: 0, pointerType: 'pen' });
		await fireEvent.pointerMove(n, { clientX: 100, clientY: 200, buttons: 1, pointerType: 'pen' });
		expect(cell('ship').dataset.connect).toBe('over');
		await fireEvent.pointerUp(n, { clientX: 100, clientY: 200, pointerType: 'pen' });
		expect(onthen).toHaveBeenCalledWith('review', 'o-later', { step: 'ship' });
	});

	it('says the same reconnect twice in the live region, clearing it in between', async () => {
		graph();
		const region = screen.getByTestId('connect-announce');
		const said: string[] = [];
		const watch = new MutationObserver(() => said.push(region.textContent ?? ''));
		watch.observe(region, { childList: true, characterData: true, subtree: true });
		for (let i = 0; i < 2; i++) {
			await down(outputNode('review:o-later'));
			await moveTo(endOf(''));
			await upOn(endOf(''));
			await tick();
		}
		watch.disconnect();
		expect(said.filter((t) => t === 'Output Later now ends the run')).toHaveLength(2);
		expect(region.textContent).toBe('Output Later now ends the run');
	});
});

describe('auto-scroll while dragging a connector (IMM-3272)', () => {
	afterEach(() => {
		vi.useRealTimers();
		cleanup();
	});

	/** The graph in a 600px scroll box (jsdom does not scroll, so scrollTop is a plain number). */
	function scroller() {
		const box = document.body.firstElementChild as HTMLElement;
		box.style.overflowY = 'auto';
		box.getBoundingClientRect = () => ({ top: 0, bottom: 600, left: 0, right: 800, width: 800, height: 600, x: 0, y: 0, toJSON() {} }) as DOMRect;
		Object.defineProperty(box, 'scrollTop', { value: 0, writable: true, configurable: true });
		return box;
	}

	it('scrolls while the pointer is near an edge, faster nearer it, and stops on release', async () => {
		vi.useFakeTimers({ toFake: ['requestAnimationFrame', 'cancelAnimationFrame'] });
		graph();
		const box = scroller();
		await down(outputNode('review:o-later'), 100, 300);
		await moveTo(cell('ship'), 100, 590);
		const t0 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		const t1 = box.scrollTop;
		expect(t1).toBeGreaterThan(t0);
		// The line's end stays under the pointer as the content scrolls.
		expect(line()).not.toBeNull();
		// Nearer the edge is faster.
		await moveTo(cell('ship'), 100, 570);
		await vi.advanceTimersByTimeAsync(100);
		const slow = box.scrollTop - t1;
		await moveTo(cell('ship'), 100, 599);
		const t2 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop - t2).toBeGreaterThan(slow);
		// The top edge scrolls back up.
		await moveTo(cell('ship'), 100, 5);
		const t3 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop).toBeLessThan(t3);
		// Away from the edges it stops, and so it does on release.
		await moveTo(cell('ship'), 100, 300);
		const t4 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop).toBe(t4);
		await moveTo(cell('ship'), 100, 590);
		await upOn(cell('ship'), 100, 590);
		const t5 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop).toBe(t5);
	});

	it('stops when the drag is cancelled, and when the graph is destroyed', async () => {
		vi.useFakeTimers({ toFake: ['requestAnimationFrame', 'cancelAnimationFrame'] });
		graph();
		const box = scroller();
		await down(outputNode('review:o-later'), 100, 300);
		await moveTo(cell('ship'), 100, 590);
		await vi.advanceTimersByTimeAsync(50);
		await fireEvent.keyDown(window, { key: 'Escape' });
		const t = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop).toBe(t);

		await down(outputNode('review:o-later'), 100, 300);
		await moveTo(cell('ship'), 100, 590);
		await vi.advanceTimersByTimeAsync(50);
		const cancel = vi.spyOn(window, 'cancelAnimationFrame');
		cleanup();
		expect(cancel).toHaveBeenCalled();
		const t2 = box.scrollTop;
		await vi.advanceTimersByTimeAsync(100);
		expect(box.scrollTop).toBe(t2);
	});
});
