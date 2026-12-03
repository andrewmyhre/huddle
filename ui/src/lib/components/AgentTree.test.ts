import { render } from '@testing-library/svelte';
import { describe, expect, it } from 'vitest';
import type { LabAgent } from '$lib/api';
import AgentTree from './AgentTree.svelte';
import { IMAGE_CAPABILITY_MESSAGE } from '$lib/providerError';

const agent = (provider_error: string, error = '') =>
	({ id: 'a', name: 'a', state: 'working', model: '', activity: '', error, provider_error, children: [] }) as unknown as LabAgent;

describe('AgentTree provider error (IMM-2719)', () => {
	it('says a capability error is permanent, not that the provider is failing', () => {
		const { container } = render(AgentTree, { roots: [agent('API Error: 500 image input is not supported - usually temporary')] });
		expect(container.textContent).toContain(IMAGE_CAPABILITY_MESSAGE);
		expect(container.textContent).not.toMatch(/Provider failing|temporary/);
	});
	it('keeps "Provider failing" for any other error', () => {
		const { container } = render(AgentTree, { roots: [agent('HTTP 503')] });
		expect(container.textContent).toContain('Provider failing: HTTP 503');
	});
	it('shows the permanent wording for a failed agent error and keeps the raw text in the tooltip', () => {
		const raw = 'API Error: 500 image input is not supported - usually temporary';
		const { container } = render(AgentTree, { roots: [agent('', raw)] });
		const p = container.querySelector('p.error')!;
		expect(p.textContent).toBe(IMAGE_CAPABILITY_MESSAGE);
		expect(p.getAttribute('title')).toBe(raw);
	});
});
