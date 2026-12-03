import { typeMarkdown } from './editorTestKit';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import {
	ApiError,
	createSession,
	listSessionPage,
	listProjectProviders,
	sendSessionMessage,
	getSession,
	listSessionEvents,
	type Session
} from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import { parseOptions, parseSchema, parseTemperature, splitOptionErrors, temperatureRefusal } from './sessionOptions';
import NewSession from './NewSession.svelte';
import FollowUpBox from './FollowUpBox.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		createSession: vi.fn(),
		sendSessionMessage: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn()
	};
});

const createMock = createSession as ReturnType<typeof vi.fn>;
const sendMock = sendSessionMessage as ReturnType<typeof vi.fn>;

function conv(id: string, status = 'idle'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

function problem(errors: { location: string; message: string }[], detail = 'validation failed') {
	return { type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail, errors };
}

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [], next_cursor: null } as never);
	vi.mocked(listProjectProviders).mockResolvedValue({
		providers: [{ id: 'p1', name: 'Local', accepts_temperature: true, models: ['m1'] }],
		default: null
	} as never);
	vi.mocked(getSession).mockResolvedValue({ session: conv('c1'), messages: [], view: null } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	createMock.mockReset().mockResolvedValue(conv('c1'));
	sendMock.mockReset().mockResolvedValue({ n: 2 });
});

afterEach(cleanup);

async function composer() {
	const ctrl = new SessionController('proj');
	await ctrl.load();
	render(NewSession, { ctrl });
	return ctrl;
}

async function type(label: string, value: string) {
	const field = screen.getByLabelText(label);
	// The message fields are editors, not inputs: their text goes in through the editor.
	if (field.classList.contains('ProseMirror')) {
		await typeMarkdown(field, value);
		return;
	}
	await fireEvent.input(field, { target: { value } });
}

describe('option parsing', () => {
	it('treats empty text as not set', () => {
		expect(parseTemperature('  ')).toEqual({});
		expect(parseSchema('')).toEqual({});
		expect(parseOptions('', '')).toEqual({ options: {}, errors: {} });
	});

	it('accepts 0 as a temperature to send', () => {
		expect(parseTemperature('0')).toEqual({ value: 0 });
		expect(parseTemperature('2')).toEqual({ value: 2 });
	});

	it('refuses a non-number and a value outside 0 to 2', () => {
		expect(parseTemperature('hot').error).toMatch(/number/);
		expect(parseTemperature('2.1').error).toMatch(/0 to 2/);
		expect(parseTemperature('-0.1').error).toMatch(/0 to 2/);
		expect(parseTemperature('Infinity').error).toMatch(/number/);
	});

	it('validates the schema as JSON and as an object', () => {
		expect(parseSchema('{"type":').error).toMatch(/not valid JSON/);
		expect(parseSchema('[1]').error).toMatch(/object/);
		expect(parseSchema('null').error).toMatch(/object/);
		expect(parseSchema('true').error).toMatch(/object/);
		expect(parseSchema('"x"').error).toMatch(/object/);
		expect(parseSchema(' {"type":"object"} ').value).toEqual({ type: 'object' });
		expect(parseSchema(JSON.stringify({ d: 'x'.repeat(65 * 1024) })).error).toMatch(/64 KiB/);
	});

	it('maps only the option fields of a 422 and returns the rest', () => {
		const e = new ApiError(
			422,
			'POST x',
			problem([
				{ location: 'body.temperature', message: 'no temperature' },
				{ location: 'body.model', message: 'unknown model' }
			])
		);
		const s = splitOptionErrors(e);
		expect(s.fields).toEqual({ temperature: 'no temperature' });
		expect(s.rest).toBe('validation failed: body.model: unknown model');
		expect(splitOptionErrors(new ApiError(422, 'x', problem([{ location: 'body.model', message: 'bad' }]))).rest).toBeNull();
		expect(splitOptionErrors(new ApiError(409, 'x', problem([{ location: 'body.temperature', message: 'm' }]))).rest).toBeNull();
		expect(splitOptionErrors(new Error('x')).rest).toBeNull();
	});
});

describe('new session options', () => {
	async function fill() {
		await type('First message', 'hello');
		await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
	}

	it('sends neither field when they are empty', async () => {
		await composer();
		await fill();
		await vi.waitFor(() => expect(createMock).toHaveBeenCalled());
		const input = createMock.mock.calls[0][2];
		expect(input).toEqual({ message: 'hello', provider_id: 'p1', model: 'm1' });
		expect('temperature' in input).toBe(false);
		expect('output_schema' in input).toBe(false);
	});

	it('sends the temperature and the parsed schema when set', async () => {
		await composer();
		await type('Temperature', '0');
		await type('Output schema', '{"type":"object"}');
		await fill();
		await vi.waitFor(() => expect(createMock).toHaveBeenCalled());
		expect(createMock.mock.calls[0][2]).toEqual({
			message: 'hello',
			provider_id: 'p1',
			model: 'm1',
			temperature: 0,
			output_schema: { type: 'object' }
		});
	});

	it('does not call the API on bad JSON and shows the error by the field', async () => {
		const ctrl = await composer();
		await type('Output schema', '[1]');
		await fill();
		expect(createMock).not.toHaveBeenCalled();
		expect(screen.getByText('The schema must be a JSON object.')).toBeTruthy();
		expect(ctrl.starting).toBe(false);
		await type('Temperature', '9');
		await fill();
		expect(screen.getByText('Temperature must be from 0 to 2.')).toBeTruthy();
	});

	it('shows a 422 at body.temperature next to the temperature and keeps other errors as before', async () => {
		createMock.mockRejectedValue(
			new ApiError(
				422,
				'POST x',
				problem([
					{ location: 'body.temperature', message: 'the provider does not take a temperature' },
					{ location: 'body.model', message: 'unknown model' }
				])
			)
		);
		const ctrl = await composer();
		await type('Temperature', '0.5');
		await fill();
		await vi.waitFor(() => expect(ctrl.optionErrors.temperature).toBe('the provider does not take a temperature'));
		expect(screen.getByText('the provider does not take a temperature')).toBeTruthy();
		expect(ctrl.runError).toBe('validation failed: body.model: unknown model');
		expect(ctrl.optionErrors.output_schema).toBeUndefined();
	});

	it('shows a 422 at body.output_schema next to the schema alone', async () => {
		createMock.mockRejectedValue(new ApiError(422, 'POST x', problem([{ location: 'body.output_schema', message: 'invalid schema' }])));
		const ctrl = await composer();
		await type('Output schema', '{"type":"nope"}');
		await fill();
		await vi.waitFor(() => expect(ctrl.optionErrors.output_schema).toBe('invalid schema'));
		expect(ctrl.runError).toBeNull();
	});

	it('clears the options after a successful start', async () => {
		const ctrl = await composer();
		await type('Temperature', '1');
		await type('Output schema', '{}');
		await fill();
		await vi.waitFor(() => expect(ctrl.temperature).toBe(''));
		expect(ctrl.outputSchema).toBe('');
	});
});

describe('follow-up options', () => {
	function followBox() {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv(conv('c1', 'idle'));
		render(FollowUpBox, { ctrl, s: ctrl.session });
		return ctrl;
	}

	it('shows the status row under the box, with no filter glyph when nothing opens filters (IMM-2490)', () => {
		followBox();
		expect(screen.getByTestId('status-row')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Filters' })).toBeNull();
	});

	it('sends a plain follow-up with no options argument', async () => {
		followBox();
		await type('Follow-up', 'again');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0].slice(2)).toEqual(['c1', 'again']);
	});

	it('sends the temperature and schema of the follow-up', async () => {
		const ctrl = followBox();
		await type('Follow-up', 'again');
		await type('Temperature', '0.7');
		await type('Output schema', '{"type":"object"}');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0].slice(2)).toEqual(['c1', 'again', { temperature: 0.7, output_schema: { type: 'object' } }]);
		await vi.waitFor(() => expect(ctrl.followTemperature).toBe(''));
		expect(ctrl.followSchema).toBe('');
	});

	it('refuses bad JSON before sending and keeps the text', async () => {
		const ctrl = followBox();
		await type('Follow-up', 'again');
		await type('Output schema', '{oops');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		expect(sendMock).not.toHaveBeenCalled();
		expect(screen.getByText('The schema is not valid JSON.')).toBeTruthy();
		expect(ctrl.followUp).toBe('again');
	});

	it('maps a 422 at body.temperature to the follow-up temperature field', async () => {
		sendMock.mockRejectedValue(new ApiError(422, 'POST x', problem([{ location: 'body.temperature', message: 'refused here' }])));
		const ctrl = followBox();
		await type('Follow-up', 'again');
		await type('Temperature', '1');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(ctrl.followOptionErrors.temperature).toBe('refused here'));
		expect(ctrl.followError).toBeNull();
		expect(ctrl.followUp).toBe('again');
	});

	it('hides the options when the session takes no more messages', () => {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv(conv('c1', 'stopped'));
		render(FollowUpBox, { ctrl, s: ctrl.session });
		expect(screen.queryByLabelText('Temperature')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Options' })).toBeNull();
	});

	it('opens the options panel when either option is invalid (IMM-2418)', async () => {
		for (const field of ['temperature', 'output_schema'] as const) {
			const ctrl = new SessionController('proj');
			ctrl.session = newConv(conv('c1', 'idle'));
			ctrl.followOptionErrors = { [field]: 'bad' };
			const { unmount } = render(FollowUpBox, { ctrl, s: ctrl.session });
			await Promise.resolve();
			expect(screen.getByRole('button', { name: 'Options' }).getAttribute('aria-expanded'), field).toBe('true');
			unmount();
		}
	});
});

describe('temperature by provider', () => {
	it('follows accepts_temperature from the server and leaves an unknown provider enabled', () => {
		expect(temperatureRefusal({ accepts_temperature: true })).toBeNull();
		expect(temperatureRefusal({ accepts_temperature: false })).toMatch(/takes no temperature/);
		expect(temperatureRefusal(undefined)).toBeNull();
	});

	async function withKinds() {
		vi.mocked(listProjectProviders).mockResolvedValue({
			providers: [
				{ id: 'p1', name: 'Claude', accepts_temperature: false, models: ['c1'] },
				{ id: 'p2', name: 'Local', accepts_temperature: true, models: ['m1'] }
			],
			default: null
		} as never);
		const ctrl = new SessionController('proj');
		await ctrl.load();
		return ctrl;
	}

	it('disables the temperature with an explanation for the chosen provider and re-enables it on change', async () => {
		const ctrl = await withKinds();
		render(NewSession, { ctrl });
		const input = screen.getByLabelText('Temperature') as HTMLInputElement;
		expect(input.disabled).toBe(true);
		expect(screen.getByTestId('temperature-refusal').textContent).toMatch(/takes no temperature/);
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'p2' } });
		expect(input.disabled).toBe(false);
		expect(screen.queryByTestId('temperature-refusal')).toBeNull();
	});

	it('does not send a typed temperature once the provider refuses it', async () => {
		const ctrl = await withKinds();
		render(NewSession, { ctrl });
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'p2' } });
		await type('Temperature', '0.5');
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'p1' } });
		await type('First message', 'hi');
		await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
		await vi.waitFor(() => expect(createMock).toHaveBeenCalled());
		expect('temperature' in createMock.mock.calls[0][2]).toBe(false);
	});

	it('disables the follow-up temperature by the open session provider name', async () => {
		const ctrl = await withKinds();
		ctrl.session = newConv({ ...conv('c1', 'idle'), provider_name: 'Claude' } as Session);
		render(FollowUpBox, { ctrl, s: ctrl.session });
		expect((screen.getByLabelText('Temperature') as HTMLInputElement).disabled).toBe(true);
		cleanup();
		ctrl.session = newConv({ ...conv('c1', 'idle'), provider_name: 'Local' } as Session);
		render(FollowUpBox, { ctrl, s: ctrl.session });
		expect((screen.getByLabelText('Temperature') as HTMLInputElement).disabled).toBe(false);
	});
});
