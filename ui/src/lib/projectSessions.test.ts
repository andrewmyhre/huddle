import { describe, it, expect, vi } from 'vitest';
import type { Session } from '$lib/api';
import { hasRunStatus, isDismissable, isListedStatus, openProjectSession } from './projectSessions';

const row = (status: string) => ({ id: 'cid', status: status as Session['status'], project_id: 'pid' });

describe('openProjectSession (IMM-2553)', () => {
	it.each(['running', 'queued', 'idle'])('opens a %s session without resuming', async (s) => {
		const resume = vi.fn();
		const goto = vi.fn();
		await openProjectSession(row(s), { resume, goto });
		expect(resume).not.toHaveBeenCalled();
		expect(goto).toHaveBeenCalledWith('/?session=cid');
	});

	it('resumes a stopped session before navigating', async () => {
		const order: string[] = [];
		const resume = vi.fn(async () => void order.push('resume'));
		const goto = vi.fn(() => void order.push('goto'));
		await openProjectSession(row('stopped'), { resume, goto });
		expect(order).toEqual(['resume', 'goto']);
		expect(resume).toHaveBeenCalledWith(row('stopped'));
	});

	// IMM-2618: a failed session opens read-only (a resume answers 409) and an interrupted one resumes with its next message.
	it.each(['failed', 'interrupted'])('opens a %s session as it is, without a resume', async (s) => {
		const resume = vi.fn();
		const goto = vi.fn();
		await openProjectSession(row(s), { resume, goto });
		expect(resume).not.toHaveBeenCalled();
		expect(goto).toHaveBeenCalledWith('/?session=cid');
	});

	it('does not navigate when the resume fails', async () => {
		const goto = vi.fn();
		await expect(openProjectSession(row('stopped'), { resume: async () => Promise.reject(new Error('x')), goto })).rejects.toThrow('x');
		expect(goto).not.toHaveBeenCalled();
	});

	it('keeps "has a run" and "is listed" apart (IMM-2618)', () => {
		const all = ['running', 'queued', 'idle', 'stopped', 'failed', 'interrupted'];
		expect(all.map(hasRunStatus)).toEqual([true, true, true, false, false, false]);
		expect(all.map(isListedStatus)).toEqual([true, true, true, false, true, true]);
		expect(all.map(isDismissable)).toEqual([false, false, false, false, true, true]);
	});
});
