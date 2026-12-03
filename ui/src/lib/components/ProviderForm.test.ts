import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/svelte';
import ProviderForm from './ProviderForm.svelte';
import type { Provider, CreateProviderInput, PatchProviderInput } from '$lib/api';

const anthropicProvider: Provider = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'Anthropic',
	kind: 'anthropic_api_key',
	base_url: 'https://api.anthropic.com',
	credential_set: true,
	inline_attachments: true,
	concurrency_limit: 4,
	run_cap_seconds: null,
	allowed_models: [],
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const withoutCredential: Provider = { ...anthropicProvider, id: '22222222-2222-4222-8222-222222222222', credential_set: false, concurrency_limit: null };

// A provider already restricted to a specific set of models (edit mode).
const withModels: Provider = {
	...anthropicProvider,
	id: '33333333-3333-4333-8333-333333333333',
	allowed_models: ['claude-3-opus', 'claude-3-sonnet']
};

describe('ProviderForm (add)', () => {
	it('submits name, kind, base url and credential', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'openai_compatible' } });
		fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://api.openai.com' } });
		fireEvent.input(screen.getByLabelText('Credential'), { target: { value: 'sk-123' } });

		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));

		expect(onSubmit).toHaveBeenCalledTimes(1);
		expect(onSubmit.mock.calls[0][0]).toEqual({
			name: 'Anthropic',
			kind: 'openai_compatible',
			base_url: 'https://api.openai.com',
			credential: 'sk-123'
		});
	});

	it('omits the concurrency limit when it is left blank', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Ollama' } });
		fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'ollama' } });

		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));

		const payload = onSubmit.mock.calls[0][0] as CreateProviderInput;
		expect(payload).toEqual({ name: 'Ollama', kind: 'ollama' });
		expect('credential' in payload).toBe(false);
		expect('concurrency_limit' in payload).toBe(false);
	});

	it('sends the concurrency limit when one is typed', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.input(screen.getByLabelText('Concurrency limit'), { target: { value: '4' } });

		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));

		const payload = onSubmit.mock.calls[0][0] as CreateProviderInput;
		expect(payload.name).toBe('Anthropic');
		expect(payload.concurrency_limit).toBe(4);
	});

	it('omits the run cap when blank and sends it in seconds when typed (IMM-2201)', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		expect('run_cap_seconds' in (onSubmit.mock.calls[0][0] as CreateProviderInput)).toBe(false);
		fireEvent.input(screen.getByLabelText('Run cap (minutes)'), { target: { value: '2' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		expect((onSubmit.mock.calls[1][0] as CreateProviderInput).run_cap_seconds).toBe(120);
	});

	it('has no inline attachments checkbox and never sends the field (IMM-2718)', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });
		expect(screen.queryByLabelText('Inline image and PDF attachments')).toBeNull();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'A' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		expect('inline_attachments' in (onSubmit.mock.calls[0][0] as CreateProviderInput)).toBe(false);
		// Add mode has nothing to show yet: the models are not known.
		expect(screen.queryByTestId('model-capabilities')).toBeNull();
	});

	it('omits allowed_models when none are added', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));

		expect('allowed_models' in (onSubmit.mock.calls[0][0] as CreateProviderInput)).toBe(false);
	});

	it('sends allowed_models when models are added', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'add', onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.input(screen.getByLabelText('Allowed models'), { target: { value: 'claude-3-opus' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add model' }));
		fireEvent.input(screen.getByLabelText('Allowed models'), { target: { value: 'claude-3-sonnet' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add model' }));

		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));

		expect((onSubmit.mock.calls[0][0] as CreateProviderInput).allowed_models).toEqual([
			'claude-3-opus',
			'claude-3-sonnet'
		]);
	});

	it('offers every kind except the removed anthropic_subscription (IMM-2046)', () => {
		render(ProviderForm, { props: { mode: 'add', onSubmit: vi.fn() } });

		const select = screen.getByLabelText('Kind') as HTMLSelectElement;
		expect([...select.options].map((o) => o.value)).toEqual([
			'anthropic_api_key',
			'openai_compatible',
			'litellm',
			'ollama',
			'deepseek'
		]);
	});
});

describe('ProviderForm (edit)', () => {
	it('shows name and base url but never pre-fills the credential', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });

		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Anthropic');
		expect((screen.getByLabelText('Base URL') as HTMLInputElement).value).toBe('https://api.anthropic.com');
		// The credential is write-only: no field until Replace, and it stays empty.
		expect(screen.queryByLabelText('New credential')).toBeNull();
		expect(screen.getByRole('status').textContent).toContain('set');

		fireEvent.click(screen.getByRole('button', { name: 'Replace' }));
		expect((screen.getByLabelText('New credential') as HTMLInputElement).value).toBe('');
	});

	it('reports a credential as not set when the provider has none', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: withoutCredential, onSubmit: vi.fn() } });
		expect(screen.getByRole('status').textContent).toContain('not set');
	});

	it('sends the new credential when Replace is used', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });

		fireEvent.click(screen.getByRole('button', { name: 'Replace' }));
		fireEvent.input(screen.getByLabelText('New credential'), { target: { value: 'sk-rotated' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = onSubmit.mock.calls[0][0] as PatchProviderInput;
		expect(payload.credential).toBe('sk-rotated');
		// Kind cannot change and is never sent on a patch.
		expect('kind' in payload).toBe(false);
	});

	it('sends a null credential to clear it', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });

		fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = onSubmit.mock.calls[0][0] as PatchProviderInput;
		expect(payload.credential).toBeNull();
	});

	it('omits the credential when it is left untouched', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Anthropic (work)' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = onSubmit.mock.calls[0][0] as PatchProviderInput;
		expect(payload.name).toBe('Anthropic (work)');
		expect('credential' in payload).toBe(false);
	});

	it('pre-fills the stored concurrency limit', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });
		expect((screen.getByLabelText('Concurrency limit') as HTMLInputElement).value).toBe('4');
	});

	it('shows a stored run cap in minutes and sends it back in seconds (IMM-2201)', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: { ...anthropicProvider, run_cap_seconds: 5400 }, onSubmit } });
		expect((screen.getByLabelText('Run cap (minutes)') as HTMLInputElement).value).toBe('90');
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).run_cap_seconds).toBe(5400);
	});

	it('sends a new run cap, and null when the field is emptied (IMM-2201)', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });
		expect((screen.getByLabelText('Run cap (minutes)') as HTMLInputElement).value).toBe('');
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).run_cap_seconds).toBeNull();
		fireEvent.input(screen.getByLabelText('Run cap (minutes)'), { target: { value: '30' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((onSubmit.mock.calls[1][0] as PatchProviderInput).run_cap_seconds).toBe(1800);
	});

	it('leaves the stored inline override alone: a PATCH never carries it (IMM-2718)', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: { ...anthropicProvider, inline_attachments: true }, onSubmit } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect('inline_attachments' in (onSubmit.mock.calls[0][0] as PatchProviderInput)).toBe(false);
	});

	it('shows each model\'s detected input support read-only on edit (IMM-2718)', () => {
		render(ProviderForm, {
			props: {
				mode: 'edit',
				existing: anthropicProvider,
				onSubmit: vi.fn(),
				capabilities: [
					{ model: 'qwen-vl', images: 'yes', pdfs: 'no', source: 'detected' },
					{ model: 'qwen-text', images: 'no', pdfs: 'no', source: 'detected' },
					{ model: 'idle', images: 'unknown', pdfs: 'unknown', source: 'none' }
				]
			}
		});
		const row = (m: string) => screen.getByTestId(`cap-${m}`).textContent!.replace(/\s+/g, ' ').trim();
		expect(row('qwen-vl')).toBe('qwen-vl Images: yes PDFs: no');
		expect(row('qwen-text')).toBe('qwen-text Images: no PDFs: no');
		expect(row('idle')).toBe('idle Images: unknown PDFs: unknown');
		// Read-only: no control in the block.
		expect(screen.getByTestId('model-capabilities').querySelector('input, select, button')).toBeNull();
	});

	it('starts with a blank limit for an unlimited provider', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: withoutCredential, onSubmit: vi.fn() } });
		expect((screen.getByLabelText('Concurrency limit') as HTMLInputElement).value).toBe('');
	});

	it('sends the new limit when it is changed', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });

		fireEvent.input(screen.getByLabelText('Concurrency limit'), { target: { value: '8' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).concurrency_limit).toBe(8);
	});

	it('sends a null limit when the field is emptied', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });

		fireEvent.input(screen.getByLabelText('Concurrency limit'), { target: { value: '' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).concurrency_limit).toBeNull();
	});

	it('pre-fills the stored allowed models as removable chips', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: withModels, onSubmit: vi.fn() } });

		expect(screen.getByRole('button', { name: 'Remove claude-3-opus' })).not.toBeNull();
		expect(screen.getByRole('button', { name: 'Remove claude-3-sonnet' })).not.toBeNull();
	});

	it('sends the stored models unchanged when saved', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: withModels, onSubmit } });

		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).allowed_models).toEqual([
			'claude-3-opus',
			'claude-3-sonnet'
		]);
	});

	it('sends a null allowed_models when all chips are removed', () => {
		const onSubmit = vi.fn();
		render(ProviderForm, { props: { mode: 'edit', existing: withModels, onSubmit } });

		fireEvent.click(screen.getByRole('button', { name: 'Remove claude-3-opus' }));
		fireEvent.click(screen.getByRole('button', { name: 'Remove claude-3-sonnet' }));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		expect((onSubmit.mock.calls[0][0] as PatchProviderInput).allowed_models).toBeNull();
	});

	it('offers the upstream models as suggestions when availableModels is provided', () => {
		render(ProviderForm, {
			props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn(), availableModels: ['claude-3-opus', 'claude-3-5-sonnet'] }
		});

		const list = document.querySelector('datalist#pf-model-list');
		expect(list).not.toBeNull();
		expect([...(list as HTMLDataListElement).querySelectorAll('option')].map((o) => o.value)).toEqual([
			'claude-3-opus',
			'claude-3-5-sonnet'
		]);
	});

	it('shows no suggestions when availableModels is empty', () => {
		render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });
		expect(document.querySelector('datalist#pf-model-list')).toBeNull();
	});

	describe('changing the base URL (IMM-2242, IMM-2243)', () => {
		const warning = () => screen.queryByText(/clears the stored credential/);

		it('warns before Save that a changed base URL clears the stored credential', () => {
			render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });
			expect(warning()).toBeNull();
			fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
			expect(warning()).toBeTruthy();
			// The status line agrees with what Save will do.
			expect(screen.getByText('not set')).toBeTruthy();
			// And the field points at the warning for a screen reader.
			expect(screen.getByLabelText('Base URL').getAttribute('aria-describedby')).toBe('pf-base-warning');
		});

		it('does not warn when the URL is put back to the stored one', () => {
			render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });
			const base = screen.getByLabelText('Base URL');
			fireEvent.input(base, { target: { value: 'https://elsewhere.example' } });
			fireEvent.input(base, { target: { value: anthropicProvider.base_url } });
			expect(warning()).toBeNull();
			expect(screen.getByText('set')).toBeTruthy();
		});

		it('does not warn when no credential is stored, so there is nothing to clear', () => {
			render(ProviderForm, { props: { mode: 'edit', existing: withoutCredential, onSubmit: vi.fn() } });
			fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
			expect(warning()).toBeNull();
		});

		it('stops warning once a new credential is entered, and sends it with the new URL', () => {
			const onSubmit = vi.fn();
			render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit } });
			fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
			expect(warning()).toBeTruthy();
			fireEvent.click(screen.getByRole('button', { name: 'Replace' }));
			fireEvent.input(screen.getByLabelText('New credential'), { target: { value: 'sk-new' } });
			expect(warning()).toBeNull();
			fireEvent.click(screen.getByRole('button', { name: 'Save' }));
			const body = onSubmit.mock.calls[0][0] as PatchProviderInput;
			expect([body.base_url, body.credential]).toEqual(['https://elsewhere.example', 'sk-new']);
		});

		it('stops warning when the credential is cleared on purpose', () => {
			render(ProviderForm, { props: { mode: 'edit', existing: anthropicProvider, onSubmit: vi.fn() } });
			fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
			fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
			expect(warning()).toBeNull();
		});

		it('never warns when adding', () => {
			render(ProviderForm, { props: { mode: 'add', onSubmit: vi.fn() } });
			fireEvent.input(screen.getByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
			expect(warning()).toBeNull();
		});
	});
});
