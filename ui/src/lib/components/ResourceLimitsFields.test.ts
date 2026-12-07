import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import ResourceLimitsFields from './ResourceLimitsFields.svelte';
import { getMe, getResourceCeiling, type Me } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMe: vi.fn(), getResourceCeiling: vi.fn() };
});

const meMock = vi.mocked(getMe);
const ceilingMock = vi.mocked(getResourceCeiling);

beforeEach(() => {
	vi.clearAllMocks();
	ceilingMock.mockResolvedValue({ memory_limit: '6Gi', memory_request: '', cpu_limit: '2' });
});
afterEach(cleanup);

const props = { idPrefix: 'x', value: { memory_limit: '', memory_request: '', cpu_limit: '' } };

describe('the ceiling hint (IMM-3094)', () => {
	it('shows a global Admin the ceiling', async () => {
		meMock.mockResolvedValue({ roles: [{ role: 'Admin', domain: 'global' }] } as unknown as Me);
		render(ResourceLimitsFields, props);
		expect(await screen.findByText(/Most the Admin allows here: memory limit 6Gi, 2 CPU\./)).toBeTruthy();
	});

	it('never reads the ceiling for anyone else', async () => {
		meMock.mockResolvedValue({ roles: [{ role: 'Organization Admin', domain: 'org:1' }] } as unknown as Me);
		render(ResourceLimitsFields, props);
		await waitFor(() => expect(meMock).toHaveBeenCalled());
		await Promise.resolve();
		expect(ceilingMock).not.toHaveBeenCalled();
		expect(screen.queryByText(/Most the Admin allows/)).toBeNull();
	});
});
