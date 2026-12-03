import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import DismissAllConfirm from './DismissAllConfirm.svelte';

afterEach(cleanup);

const rows = [{ id: 'a' }, { id: 'b' }];

describe('DismissAllConfirm wording (IMM-2799)', () => {
	it('titles the control Move to Closed, and asks in the Closed words', async () => {
		render(DismissAllConfirm, { rows, ondismiss: vi.fn().mockResolvedValue(undefined) });
		const button = screen.getByRole('button', { name: 'Dismiss all (2)' });
		expect(button.getAttribute('title')).toBe('Move to Closed');
		await fireEvent.click(button);
		expect(screen.getByText('Move 2 sessions to Closed?')).toBeTruthy();
		expect(screen.queryByText(/History/)).toBeNull();
	});

	it('dismisses the rows the question named when Yes is tapped', async () => {
		const ondismiss = vi.fn().mockResolvedValue(undefined);
		render(DismissAllConfirm, { rows, ondismiss });
		await fireEvent.click(screen.getByRole('button', { name: 'Dismiss all (2)' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, dismiss all 2' }));
		expect(ondismiss).toHaveBeenCalledWith(rows);
	});
});
