import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';

vi.mock('$lib/components/NewSessionForm.svelte', async () => ({ default: (await import('$lib/testing/NewSessionFormStub.svelte')).default }));
import NewSessionPane from './NewSessionPane.svelte';

// IMM-2756: the New session page's organization link.
const orgs = [
	{ id: 'o-1', name: 'Acme' },
	{ id: 'o-2', name: 'Bolt' }
];
afterEach(cleanup);

const props = (o: Record<string, unknown> = {}) => ({ projects: [], organizations: orgs, currentID: 'o-1', onstarted: () => {}, ...o });
const formOrg = () => screen.getByTestId('form-org').textContent;
async function pick(name: string) {
	await fireEvent.click(screen.getByRole('button', { name: /^Organization:/ }));
	await fireEvent.click(screen.getByRole('option', { name }));
}

describe('the New session organization link', () => {
	it('starts at the main menu organization, which is the form\'s organization', () => {
		render(NewSessionPane, props());
		expect(screen.getByRole('button', { name: 'Organization: Acme' })).toBeTruthy();
		expect(formOrg()).toBe('o-1');
	});

	it('has no All Organizations, and a pick is the form\'s organization', async () => {
		render(NewSessionPane, props());
		await fireEvent.click(screen.getByRole('button', { name: /^Organization:/ }));
		expect(screen.queryByRole('option', { name: 'All Organizations' })).toBeNull();
		await fireEvent.click(screen.getByRole('option', { name: 'Bolt' }));
		expect(formOrg()).toBe('o-2');
	});

	it('drops the pick when the main menu organization changes', async () => {
		const { rerender } = render(NewSessionPane, props());
		await pick('Bolt');
		await rerender(props({ currentID: 'o-2' }));
		expect(formOrg()).toBe('o-2');
		await rerender(props({ currentID: 'o-1' }));
		expect(formOrg()).toBe('o-1');
	});

	it('shows no link, and lists every project, while no organization is selected', () => {
		render(NewSessionPane, props({ currentID: null }));
		expect(screen.queryByRole('button', { name: /^Organization:/ })).toBeNull();
		expect(formOrg()).toBe('none');
	});
});
