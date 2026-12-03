import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor } from '@testing-library/svelte';
import Page from './+page.svelte';
import { getOrganizationInstructions, setOrganizationInstructions, ApiError } from '$lib/api';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getOrganizationInstructions: vi.fn(), setOrganizationInstructions: vi.fn() };
});

const getMock = vi.mocked(getOrganizationInstructions);
const setMock = vi.mocked(setOrganizationInstructions);

beforeEach(() => {
	vi.clearAllMocks();
	getMock.mockResolvedValue({ body: 'Use British spelling.' });
	setMock.mockImplementation(async (_c, _id, body) => ({ body }));
});

const box = () => screen.getByLabelText('Instructions') as HTMLTextAreaElement;

describe('organization instructions tab (IMM-2567)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('lets %s read and save the text, by the organization id', async (_n, me) => {
		renderTab(Page, { me });
		await screen.findByLabelText('Instructions');
		expect(getMock).toHaveBeenCalledWith(undefined, acme.id);
		expect(box().value).toBe('Use British spelling.');
		await fireEvent.input(box(), { target: { value: 'Be brief.' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save instructions' }));
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, acme.id, 'Be brief.'));
		expect((await screen.findByRole('status')).textContent).toContain('next start or resume');
	});

	it('says projects can add to it but not override it', async () => {
		renderTab(Page, { me: acmeAdmin });
		await screen.findByLabelText('Instructions');
		expect(document.body.textContent).toContain('not remove or override');
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['no one signed in', null]
	])('offers %s no editor and asks for nothing', async (_n, me) => {
		renderTab(Page, { me });
		expect((await screen.findByRole('alert')).textContent).toContain('Organization Admin or Owner');
		expect(screen.queryByLabelText('Instructions')).toBeNull();
		expect(getMock).not.toHaveBeenCalled();
	});

	it('shows the server refusal and keeps the typed text', async () => {
		setMock.mockRejectedValue(new ApiError(422, 'PUT', { status: 422, title: 'Unprocessable Entity', type: 'about:blank', detail: 'together the most is 40960' }));
		renderTab(Page, { me: acmeAdmin });
		await screen.findByLabelText('Instructions');
		await fireEvent.input(box(), { target: { value: 'x' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save instructions' }));
		expect((await screen.findByRole('alert')).textContent).toContain('40960');
		expect(box().value).toBe('x');
	});
});
