import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import PermissionPrompt from './PermissionPrompt.svelte';
import QuestionCarousel from './QuestionCarousel.svelte';
import type { PermissionResolution, QuestionResolution } from '$lib/agentEvent';

afterEach(cleanup);

const request = { request_id: 'r1', tool_name: 'Bash', input_json: '{"command":"ls"}' } as never;
const liveP = (answered = false) => ({ request_id: 'r1', answered, suggestions: [] }) as never;
const res = (o: Partial<PermissionResolution>): PermissionResolution => ({ outcome: 'allowed', answeredBy: 'person', answerer: '', ...o });

const asked = {
	request_id: 'q1',
	questions: [{ question: 'Which colour?\nSecond line', header: 'Colour', multi_select: false, options: [{ label: 'Red', description: '' }] }]
} as never;
const liveQ = (answered = false) => ({ request_id: 'q1', answered }) as never;
const qres = (o: Partial<QuestionResolution>): QuestionResolution => ({
	outcome: 'answered',
	answeredBy: 'person',
	answerer: '',
	answers: [{ question: 'Which colour?', selected: ['Red'], custom: '', discuss: false, answer: 'Red' }],
	at: '2026-11-18T00:00:00Z',
	...o
});

describe('PermissionPrompt collapse (IMM-2416)', () => {
	it('leaves a pending prompt exactly as it was: full detail, Allow and Deny, no toggle', () => {
		const { container } = render(PermissionPrompt, { request, live: liveP() });
		expect(container.querySelector('.fold')).toBeNull();
		expect(container.textContent).toContain('The agent wants to run Bash.');
		expect(screen.getByRole('button', { name: 'Allow' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Deny' })).toBeTruthy();
		expect(container.querySelector('.input')).not.toBeNull();
	});

	const cases: [string, PermissionResolution, string][] = [
		['allowed', res({}), 'Allowed'],
		['denied', res({ outcome: 'denied' }), 'Denied'],
		['allowed by a rule', res({ answeredBy: 'rule' }), 'Allowed by a rule'],
		['timed out', res({ outcome: 'denied', answeredBy: 'timeout' }), 'Timed out'],
		['cancelled', res({ outcome: 'cancelled', answeredBy: '' }), 'Cancelled']
	];
	for (const [name, resolution, text] of cases) {
		it(`collapses ${name} to one row with the tool and outcome`, async () => {
			const { container } = render(PermissionPrompt, { request, resolution });
			const btn = screen.getByRole('button');
			expect(btn.getAttribute('aria-expanded')).toBe('false');
			expect(btn.textContent).toContain('Bash');
			expect(container.querySelector('.short')?.textContent).toBe(text);
			expect(container.querySelector('.input')).toBeNull();
			expect(container.textContent).not.toContain('The agent wants to run');
			await fireEvent.click(btn);
			expect(btn.getAttribute('aria-expanded')).toBe('true');
			expect(container.querySelector('.input')?.textContent).toContain('ls');
			expect(container.querySelector('.outcome')).not.toBeNull();
			await fireEvent.click(btn);
			expect(container.querySelector('.input')).toBeNull();
		});
	}

	it('names who answered', () => {
		const { container } = render(PermissionPrompt, { request, resolution: res({ answerer: 'u1' }), meID: 'u1' });
		expect(container.querySelector('.short')?.textContent).toBe('Allowed by you');
	});

	it('collapses answered-and-waiting', () => {
		const { container } = render(PermissionPrompt, { request, live: liveP(true) });
		expect(container.querySelector('.short')?.textContent).toBe('Answer sent, waiting for the agent');
		expect(container.querySelector('.input')).toBeNull();
	});

	it('keeps the not-answerable note visible (not resolved, not collapsed)', () => {
		const { container } = render(PermissionPrompt, { request });
		expect(container.querySelector('.fold')).toBeNull();
		expect(container.textContent).toContain('Not answerable now');
	});

	it('collapses when a resolution arrives while shown, even after being opened', async () => {
		const { container, rerender } = render(PermissionPrompt, { request, live: liveP(true) });
		await fireEvent.click(screen.getByRole('button'));
		expect(container.querySelector('.input')).not.toBeNull();
		await rerender({ request, resolution: res({}) });
		expect(container.querySelector('.input')).toBeNull();
		expect(container.querySelector('.short')?.textContent).toBe('Allowed');
	});

	it('collapses a pending prompt when its resolution arrives', async () => {
		const { container, rerender } = render(PermissionPrompt, { request, live: liveP() });
		expect(container.querySelector('.input')).not.toBeNull();
		await rerender({ request, resolution: res({ outcome: 'denied' }) });
		expect(container.querySelector('.input')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
	});
});

describe('QuestionCarousel collapse (IMM-2416)', () => {
	it('leaves a pending question exactly as it was', () => {
		const { container } = render(QuestionCarousel, { asked, live: liveQ() });
		expect(container.querySelector('.fold')).toBeNull();
		expect(container.textContent).toContain('The agent asks a question.');
		expect(screen.getByRole('button', { name: 'Send answer' })).toBeTruthy();
	});

	const cases: [string, QuestionResolution, string][] = [
		['answered', qres({}), 'Answered'],
		['timed out', qres({ answeredBy: 'timeout' }), 'Timed out'],
		['cancelled', qres({ outcome: 'cancelled', answeredBy: '' }), 'Cancelled']
	];
	for (const [name, resolution, text] of cases) {
		it(`collapses ${name} to the question's first line and the outcome`, async () => {
			const { container } = render(QuestionCarousel, { asked, resolution });
			const btn = screen.getByRole('button');
			expect(btn.getAttribute('aria-expanded')).toBe('false');
			expect(container.querySelector('.headline')?.textContent).toBe('Which colour?');
			expect(container.querySelector('.short')?.textContent).toBe(text);
			expect(container.querySelector('.answered')).toBeNull();
			await fireEvent.click(btn);
			expect(btn.getAttribute('aria-expanded')).toBe('true');
			expect(container.querySelector('.answered')).not.toBeNull();
			expect(container.querySelector('.outcome')).not.toBeNull();
		});
	}

	it('names who answered', () => {
		const { container } = render(QuestionCarousel, { asked, resolution: qres({ answerer: 'u1' }), meID: 'u1' });
		expect(container.querySelector('.short')?.textContent).toBe('Answered by you');
	});

	it('counts further questions in the headline', () => {
		const two = { request_id: 'q2', questions: [{ question: 'A?' }, { question: 'B?' }] } as never;
		const { container } = render(QuestionCarousel, { asked: two, resolution: qres({}) });
		expect(container.querySelector('.headline')?.textContent).toBe('A? (+1 more)');
	});

	it('collapses answered-and-waiting', () => {
		const { container } = render(QuestionCarousel, { asked, live: liveQ(true) });
		expect(container.querySelector('.short')?.textContent).toBe('Answer sent, waiting for the agent');
		expect(container.querySelector('.card')).toBeNull();
	});

	it('collapses when a resolution arrives while shown, even after being opened', async () => {
		const { container, rerender } = render(QuestionCarousel, { asked, live: liveQ() });
		expect(container.querySelector('.card')).not.toBeNull();
		await rerender({ asked, live: liveQ(true) });
		await fireEvent.click(screen.getByRole('button'));
		expect(container.querySelector('.card')).not.toBeNull();
		await rerender({ asked, resolution: qres({}) });
		expect(container.querySelector('.card')).toBeNull();
		expect(container.querySelector('.answered')).toBeNull();
		expect(screen.getByRole('button').getAttribute('aria-expanded')).toBe('false');
	});
});

describe('aria-controls wiring (IMM-2416)', () => {
	it('points a permission toggle at its expanded body, unique per request', async () => {
		const a = render(PermissionPrompt, { request, resolution: res({}) });
		const b = render(PermissionPrompt, { request: { ...(request as object), request_id: 'r2' } as never, resolution: res({}) });
		const [ba, bb] = [a.container.querySelector('.fold')!, b.container.querySelector('.fold')!];
		expect(ba.getAttribute('aria-controls')).toBeTruthy();
		expect(ba.getAttribute('aria-controls')).not.toBe(bb.getAttribute('aria-controls'));
		await fireEvent.click(ba);
		expect(a.container.querySelector(`#${ba.getAttribute('aria-controls')}`)?.querySelector('.input')).toBeTruthy();
	});

	it('points a question toggle at its expanded body, unique per question', async () => {
		const a = render(QuestionCarousel, { asked, resolution: qres({}) });
		const b = render(QuestionCarousel, { asked: { ...(asked as object), request_id: 'q2' } as never, resolution: qres({}) });
		const [ba, bb] = [a.container.querySelector('.fold')!, b.container.querySelector('.fold')!];
		expect(ba.getAttribute('aria-controls')).toBeTruthy();
		expect(ba.getAttribute('aria-controls')).not.toBe(bb.getAttribute('aria-controls'));
		await fireEvent.click(ba);
		expect(a.container.querySelector(`#${ba.getAttribute('aria-controls')}`)?.querySelector('.answered')).toBeTruthy();
	});
});
