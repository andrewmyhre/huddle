import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { runPoller } from './runPoller';

/** A read whose answers the test hands out, in any order. */
function reads() {
	const pending: ((v: string) => void)[] = [];
	const read = vi.fn(() => new Promise<string>((r) => pending.push(r)));
	return { read, pending };
}

describe('runPoller (IMM-3212)', () => {
	beforeEach(() => vi.useFakeTimers());
	afterEach(() => vi.useRealTimers());

	it('reads every interval while started, and not after stop', async () => {
		const read = vi.fn().mockResolvedValue('running');
		const apply = vi.fn();
		const p = runPoller(read, apply, { intervalMs: 3000 });
		p.start();
		p.start();
		expect(p.polling).toBe(true);
		await vi.advanceTimersByTimeAsync(3000);
		expect(read).toHaveBeenCalledTimes(1);
		expect(apply).toHaveBeenCalledWith('running');
		await vi.advanceTimersByTimeAsync(3000);
		expect(read).toHaveBeenCalledTimes(2);
		p.stop();
		expect(p.polling).toBe(false);
		await vi.advanceTimersByTimeAsync(9000);
		expect(read).toHaveBeenCalledTimes(2);
	});

	it('skips a tick while a read is in flight', async () => {
		const { read, pending } = reads();
		const p = runPoller(read, vi.fn(), { intervalMs: 3000 });
		p.start();
		await vi.advanceTimersByTimeAsync(9000);
		expect(read).toHaveBeenCalledTimes(1);
		pending[0]('running');
		await vi.advanceTimersByTimeAsync(3000);
		expect(read).toHaveBeenCalledTimes(2);
		p.stop();
	});

	it('drops an older answer that lands after a newer one', async () => {
		const { read, pending } = reads();
		const apply = vi.fn();
		const p = runPoller(read, apply);
		const first = p.refresh();
		const second = p.refresh();
		pending[1]('finished');
		await second;
		pending[0]('running');
		await first;
		expect(apply.mock.calls).toEqual([['finished']]);
	});

	it('supersede drops the answer in flight, and its error', async () => {
		const apply = vi.fn();
		const onError = vi.fn();
		let fail: (e: unknown) => void = () => {};
		let ok: (v: string) => void = () => {};
		const read = vi
			.fn()
			.mockImplementationOnce(() => new Promise((_, r) => (fail = r)))
			.mockImplementationOnce(() => new Promise((r) => (ok = r)));
		const p = runPoller(read, apply, { onError });
		const a = p.refresh();
		p.supersede();
		fail(new Error('late'));
		await a;
		const b = p.refresh();
		p.supersede();
		ok('running');
		await b;
		expect(apply).not.toHaveBeenCalled();
		expect(onError).not.toHaveBeenCalled();
	});

	it('hands the newest read’s error to onError', async () => {
		const onError = vi.fn();
		const p = runPoller(() => Promise.reject(new Error('down')), vi.fn(), { onError });
		await p.refresh();
		expect(onError).toHaveBeenCalledWith(new Error('down'));
	});
});
