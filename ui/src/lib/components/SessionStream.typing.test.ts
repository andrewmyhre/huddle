import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

const words = Array.from({ length: 60 }, (_, i) => `w${i}`).join(' ');
const entries = () =>
	sessionStream([], [{ seq: 1, kind: 'message', received_at: '2026-11-18T00:00:01Z', event: { agent_event: { agent_id: 'a', message: { text: words } } } } as unknown as LabEvent], false);

describe('SessionStream typing (IMM-2863)', () => {
	it('tells the page when the typing ends, so the row is not typed again', async () => {
		const typingDone = vi.fn();
		const { container } = render(SessionStream, { entries: entries(), typing: 'e1', typingDone });
		expect(container.querySelectorAll('.tw-cursor')).toHaveLength(1);
		expect(typingDone).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(3200);
		expect(typingDone).toHaveBeenCalledTimes(1);
		expect(typingDone).toHaveBeenCalledWith('e1');
		expect(container.querySelectorAll('.tw-cursor')).toHaveLength(0);
	});

	it('tells the page when it is cut short, and shows the reply whole', async () => {
		const typingDone = vi.fn();
		const { container, rerender } = render(SessionStream, { entries: entries(), typing: 'e1', typingDone });
		await rerender({ entries: entries(), typing: null, typingDone });
		expect(typingDone).toHaveBeenCalledWith('e1');
		expect(container.querySelector('.prose')?.textContent).toBe(words);
	});

	it('types nothing without a typing key', () => {
		const { container } = render(SessionStream, { entries: entries() });
		expect(container.querySelectorAll('.tw-cursor')).toHaveLength(0);
	});
});
