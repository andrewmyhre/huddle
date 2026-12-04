import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { enterAction } from './enterToSend';
import FollowUpBox from './FollowUpBox.svelte';
import NewSession from './NewSession.svelte';
import { editorOf, typeMarkdown } from './editorTestKit';

afterEach(cleanup);

const key = (over: Partial<Parameters<typeof enterAction>[0]> = {}) => ({ key: 'Enter', shiftKey: false, isComposing: false, keyCode: 13, ...over });

describe('enterAction', () => {
	it('sends on Enter when the send is allowed', () => expect(enterAction(key(), true)).toBe('send'));
	it('lets Shift+Enter through as a newline', () => expect(enterAction(key({ shiftKey: true }), true)).toBe('pass'));
	it('lets other keys through', () => expect(enterAction(key({ key: 'a' }), true)).toBe('pass'));
	it('leaves an IME composition alone, by isComposing', () => expect(enterAction(key({ isComposing: true }), true)).toBe('pass'));
	it('leaves an IME composition alone, by keyCode 229', () => expect(enterAction(key({ keyCode: 229 }), true)).toBe('pass'));
	it('on a coarse pointer Enter is a newline whatever the state', () => {
		expect(enterAction(key(), true, true)).toBe('pass');
		expect(enterAction(key(), false, true)).toBe('pass');
	});
	it('swallows Enter when the send would be refused', () => expect(enterAction(key(), false)).toBe('swallow'));
});

function follow(over: Record<string, unknown> = {}) {
	const ctrl = {
		followUp: 'hello',
		followOpen: true,
		canFollowUp: true,
		sending: false,
		stopping: false,
		followError: null,
		stopError: null,
		sendFollowUp: vi.fn(),
		followMentions: [],
		followTemperature: '',
		followSchema: '',
		followOptionErrors: {},
		followTemperatureRefusal: null,
		...over
	};
	render(FollowUpBox, { ctrl: ctrl as never, s: { session: { status: 'running' }, messages: [], view: {}, gone: false } as never });
	return ctrl;
}

describe('FollowUpBox keyboard', () => {
	it('Enter sends and is not left as a newline', async () => {
		const ctrl = follow();
		const ta = screen.getByLabelText('Follow-up');
		const notPrevented = await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(ctrl.sendFollowUp).toHaveBeenCalledTimes(1);
		expect(notPrevented).toBe(false);
	});
	it('Shift+Enter does not send: the editor adds a newline', async () => {
		const ctrl = follow();
		const ta = screen.getByLabelText('Follow-up');
		await typeMarkdown(ta, 'one');
		editorOf(ta).commands.focus('end');
		await fireEvent.keyDown(ta, { key: 'Enter', shiftKey: true });
		expect(ctrl.sendFollowUp).not.toHaveBeenCalled();
		expect(editorOf(ta).state.doc.textContent).toBe('one\n');
	});
	it('Enter during an IME composition does not send', async () => {
		const ctrl = follow();
		const ta = screen.getByLabelText('Follow-up');
		editorOf(ta).commands.focus('end');
		await fireEvent.compositionStart(ta);
		await fireEvent.keyDown(ta, { key: 'Enter', isComposing: true });
		expect(ctrl.sendFollowUp).not.toHaveBeenCalled();
		expect(ta.querySelectorAll('p').length).toBe(1);
		// The browsers that clear isComposing before the Enter that confirms a composition still send keyCode 229: it never sends.
		cleanup();
		const c2 = follow();
		await fireEvent.keyDown(screen.getByLabelText('Follow-up'), { key: 'Enter', keyCode: 229 });
		expect(c2.sendFollowUp).not.toHaveBeenCalled();
	});
	it('Enter does not send when the controller refuses (empty or busy)', async () => {
		const ctrl = follow({ canFollowUp: false });
		const notPrevented = await fireEvent.keyDown(screen.getByLabelText('Follow-up'), { key: 'Enter' });
		expect(ctrl.sendFollowUp).not.toHaveBeenCalled();
		expect(notPrevented).toBe(false);
	});
	it('keeps the Send button', async () => {
		const ctrl = follow();
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		expect(ctrl.sendFollowUp).toHaveBeenCalledTimes(1);
	});
});

describe('phones', () => {
	afterEach(() => vi.unstubAllGlobals());
	it('Enter in the follow-up box is a newline on a coarse pointer and the Send button still sends', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === '(pointer: coarse)' }));
		const ctrl = follow();
		const ta = screen.getByLabelText('Follow-up');
		await typeMarkdown(ta, 'one');
		editorOf(ta).commands.focus('end');
		await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(ctrl.sendFollowUp).not.toHaveBeenCalled();
		// The editor took the Enter as a new paragraph.
		expect(ta.querySelectorAll('p').length).toBe(2);
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		expect(ctrl.sendFollowUp).toHaveBeenCalledTimes(1);
	});
	it('Enter sends on a fine pointer', async () => {
		vi.stubGlobal('matchMedia', () => ({ matches: false }));
		const ctrl = follow();
		await fireEvent.keyDown(screen.getByLabelText('Follow-up'), { key: 'Enter' });
		expect(ctrl.sendFollowUp).toHaveBeenCalledTimes(1);
	});
});

describe('NewSession keyboard', () => {
	function compose(canStart: boolean) {
		const ctrl = {
			providers: [],
			subscriptions: [],
			providerChoice: '',
			newModels: [],
			providerID: '',
			model: '',
			title: '',
			firstMessage: 'hi',
			starting: false,
			runError: null,
			canStart,
			temperature: '',
			outputSchema: '',
			optionErrors: {},
			goalErrors: {},
			goalObjective: '',
			goalCriteria: '',
			temperatureRefusal: null,
			start: vi.fn(),
			modelsOf: () => [],
			changeProvider: vi.fn()
		};
		render(NewSession, { ctrl: ctrl as never });
		return ctrl;
	}
	it('Enter starts, Shift+Enter does not', async () => {
		const ctrl = compose(true);
		const ta = screen.getByLabelText('First message');
		await fireEvent.keyDown(ta, { key: 'Enter', shiftKey: true });
		expect(ctrl.start).not.toHaveBeenCalled();
		await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(ctrl.start).toHaveBeenCalledTimes(1);
	});
	it('Enter does not start when refused or during composition', async () => {
		const ctrl = compose(false);
		const ta = screen.getByLabelText('First message');
		await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(ctrl.start).not.toHaveBeenCalled();
		cleanup();
		const c2 = compose(true);
		const field = screen.getByLabelText('First message');
		await fireEvent.compositionStart(field);
		await fireEvent.keyDown(field, { key: 'Enter', isComposing: true });
		expect(c2.start).not.toHaveBeenCalled();
	});
});
