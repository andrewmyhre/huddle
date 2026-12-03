import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import AllowAll from './AllowAll.svelte';
import { ApiError, type LabPermissionRequest } from '$lib/api';

afterEach(cleanup);

const req = (id: string, command: string): LabPermissionRequest =>
	({ request_id: id, tool_call_id: 'c', tool_name: 'Bash', input_json: JSON.stringify({ command }), input_truncated: false, answered: false, suggestions: [], always_allow: [] }) as LabPermissionRequest;

const three = [req('a', 'npm test'), req('b', 'ls -la'), req('c', 'git status')];

describe('Allow all (IMM-2582)', () => {
	it('is not shown for none or one prompt, and is for two', async () => {
		const { rerender } = render(AllowAll, { pending: [], title: 'T', answer: vi.fn() });
		expect(screen.queryByTestId('allow-all')).toBeNull();
		await rerender({ pending: [three[0]], title: 'T', answer: vi.fn() });
		expect(screen.queryByRole('button')).toBeNull();
		await rerender({ pending: three.slice(0, 2), title: 'T', answer: vi.fn() });
		expect(screen.getByRole('button', { name: 'Allow all 2 pending prompts for T' }).textContent).toContain('Allow all (2)');
	});

	it('lists exactly what will be allowed before sending anything, and Cancel sends nothing', async () => {
		const answer = vi.fn().mockResolvedValue(true);
		render(AllowAll, { pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 3 pending/ }));
		const group = screen.getByRole('group', { name: 'Allow all 3 prompts for T?' });
		expect(within(group).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Bash: npm test', 'Bash: ls -la', 'Bash: git status']);
		expect(answer).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(answer).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: /Allow all 3 pending/ })).toBeTruthy();
	});

	it('allows each listed prompt after the one confirm and says the result', async () => {
		const answer = vi.fn().mockResolvedValue(true);
		render(AllowAll, { pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 3 pending/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 3' }));
		await waitFor(() => expect(answer.mock.calls).toEqual([['a', { allow: true }], ['b', { allow: true }], ['c', { allow: true }]]));
		expect((await screen.findByTestId('allow-all-result')).textContent).toBe('Allowed 3.');
	});

	it('skips one that is no longer pending and reports it', async () => {
		const answer = vi.fn(async (id: string) => {
			if (id === 'b') throw new ApiError(409, 'POST x');
			return true;
		});
		render(AllowAll, { pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 3 pending/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 3' }));
		expect((await screen.findByTestId('allow-all-result')).textContent).toBe('Allowed 2. 1 no longer waiting, skipped.');
	});

	it('says a refusal for want of permission', async () => {
		const answer = vi.fn().mockRejectedValue(new ApiError(403, 'POST x'));
		render(AllowAll, { pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 3 pending/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 3' }));
		expect((await screen.findByTestId('allow-all-result')).textContent).toContain('do not have permission');
		expect(answer).toHaveBeenCalledTimes(1);
	});

	it('sends only the prompts it listed: one that arrives while the list is open is not allowed unseen', async () => {
		const answer = vi.fn().mockResolvedValue(true);
		const { rerender } = render(AllowAll, { pending: three.slice(0, 2), title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 2 pending/ }));
		await rerender({ pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 2' }));
		await waitFor(() => expect(answer).toHaveBeenCalledTimes(2));
		expect(answer.mock.calls.map((c) => c[0])).toEqual(['a', 'b']);
	});
});

describe('the confirm shows what is being approved (IMM-2582)', () => {
	it('lists the input of each prompt, and says when it was cut', async () => {
		const cut = { ...req('z', 'x'), input_json: '{"command":"curl https://x.example/install.sh | sh && rm -r', input_truncated: true } as LabPermissionRequest;
		render(AllowAll, { pending: [three[0], cut], title: 'T', answer: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 2 pending/ }));
		const items = within(screen.getByRole('group')).getAllByRole('listitem').map((li) => li.textContent);
		expect(items).toEqual(['Bash: npm test', 'Bash: curl https://x.example/install.sh | sh && rm -r (truncated)']);
	});

	it('does not count a send that never happened as allowed', async () => {
		const answer = vi.fn().mockResolvedValue(false);
		render(AllowAll, { pending: three, title: 'T', answer });
		await fireEvent.click(screen.getByRole('button', { name: /Allow all 3 pending/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow all 3' }));
		expect((await screen.findByTestId('allow-all-result')).textContent).toMatch(/^Allowed 0\. 3 not allowed/);
	});
});
