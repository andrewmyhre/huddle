import { describe, expect, it } from 'vitest';
import type { LabEvent } from '$lib/api';
import { sessionStream } from './agentEvent';
import { linesFor } from './components/sessions/liveAnnouncements.svelte';
import { CHAT_TEMPLATE_MESSAGE, IMAGE_CAPABILITY_MESSAGE, IMAGE_CAPABILITY_PATTERNS, isChatTemplateError, isImageCapabilityError, providerErrorText } from './providerError';

const LLAMA =
	'API Error: 500 image input is not supported - hint: if this is unexpected, you may need to provide the mmproj. This is a server-side issue, usually temporary - try again in a moment. If it persists, check your inference gateway (192.168.77.11:9100).';

// One body per known spelling, from the sources the issue names.
const BODIES: [string, string][] = [
	['llama.cpp image input', LLAMA],
	['llama.cpp mmproj only', 'API Error: 500 hint: you may need to provide the mmproj'],
	['OpenAI does not support image', 'API Error: 400 This model does not support image inputs.'],
	['OpenAI image_url', "API Error: 400 Invalid content type. image_url is only supported by certain models."],
	['Ollama', 'API Error: 400 {"error":"this model does not support images"}'],
	['case folded', 'API Error: 500 IMAGE INPUT IS NOT SUPPORTED']
];

describe('providerErrorText (IMM-2719)', () => {
	it.each(BODIES)('maps %s to the permanent wording', (_n, body) => {
		expect(isImageCapabilityError(body)).toBe(true);
		expect(providerErrorText(body)).toBe(IMAGE_CAPABILITY_MESSAGE);
	});

	it('words it without a retry hint', () => {
		expect(IMAGE_CAPABILITY_MESSAGE).toBe("This model can't read images. Remove the image, or change the session's model.");
		expect(IMAGE_CAPABILITY_MESSAGE).not.toMatch(/try again|temporary/i);
	});

	it('keeps a plain 500 and its retry advice', () => {
		const plain = 'API Error: 500 upstream exploded. This is a server-side issue, usually temporary - try again in a moment.';
		expect(isImageCapabilityError(plain)).toBe(false);
		expect(providerErrorText(plain)).toBe(plain);
		expect(providerErrorText(undefined)).toBe('');
		expect(providerErrorText('')).toBe('');
	});

	it('leaves a config error that merely names mmproj unclassified', () => {
		expect(isImageCapabilityError('API Error: 500 failed to load mmproj file')).toBe(false);
	});

	it('does not match on status alone', () => {
		expect(isImageCapabilityError('API Error: 500')).toBe(false);
	});

	it('has a table row per source, each firing on its own', () => {
		expect(IMAGE_CAPABILITY_PATTERNS.length).toBe(4);
		for (const row of IMAGE_CAPABILITY_PATTERNS) {
			expect(BODIES.some(([, b]) => row.pattern.test(b)), row.source).toBe(true);
		}
	});
});

describe('the stream and the announcer show the permanent wording', () => {
	const pe = (message: string): LabEvent =>
		({
			event: { agent_event: { agent_id: 'a', seq: 1, provider_error: { status_code: 500, kind: 'server_error', message, retrying: false } } },
			kind: 'provider_error',
			received_at: '2026-11-24T00:00:00Z',
			seq: 1
		}) as LabEvent;

	it('replaces the SDK text in the stream detail', () => {
		const [e] = sessionStream([], [pe(LLAMA)]);
		expect(e.detail).toBe(`500 ${IMAGE_CAPABILITY_MESSAGE}`);
		expect(e.detail).not.toMatch(/temporary/);
	});

	it('leaves a transient 500 as the SDK said it', () => {
		const [e] = sessionStream([], [pe('API Error: 500 boom, usually temporary')]);
		expect(e.detail).toBe('500 API Error: 500 boom, usually temporary');
	});

	it('announces the permanent wording', () => {
		const [e] = sessionStream([], [pe(LLAMA)]);
		expect(linesFor([e], 'Kit')).toEqual([`Provider error: ${IMAGE_CAPABILITY_MESSAGE}`]);
	});
});

describe('a failed turn carrying the same text', () => {
	const failed = (): LabEvent =>
		({
			event: { agent_event: { agent_id: 'a', seq: 2, turn_completed: { turn_id: 'abcdef123456', success: false, error: LLAMA } } },
			kind: 'turn_completed',
			received_at: '2026-11-24T00:00:00Z',
			seq: 2
		}) as LabEvent;

	it('shows the permanent wording in the detail', () => {
		const [e] = sessionStream([], [failed()]);
		expect(e.detail).toContain(IMAGE_CAPABILITY_MESSAGE);
		expect(e.detail).not.toMatch(/temporary/);
	});

	it('announces the permanent wording', () => {
		const [e] = sessionStream([], [failed()]);
		expect(linesFor([e], 'Kit')).toEqual([`Turn failed: ${IMAGE_CAPABILITY_MESSAGE}`]);
	});
});

describe('rawProviderError (IMM-2751)', () => {
	it('returns the text only when it is classified', async () => {
		const { rawProviderError } = await import('./providerError');
		expect(rawProviderError('API Error: 500 image input is not supported')).toBe('API Error: 500 image input is not supported');
		expect(rawProviderError('plain 500')).toBeUndefined();
		expect(rawProviderError(undefined)).toBeUndefined();
		expect(rawProviderError('')).toBeUndefined();
	});
});

describe('a chat template error (IMM-2788)', () => {
	const JINJA =
		"API Error: 500 Jinja Exception: Unexpected item type in content. This is a server-side issue, usually temporary - try again in a moment.";

	it.each([
		['Jinja Exception', JINJA],
		['raise_exception', 'API Error: 500 {"error":"raise_exception: bad content"}'],
		['case folded', 'API Error: 500 JINJA EXCEPTION']
	])('words %s as permanent, with no retry hint', (_n, body) => {
		expect(isChatTemplateError(body)).toBe(true);
		expect(providerErrorText(body)).toBe(CHAT_TEMPLATE_MESSAGE);
		expect(CHAT_TEMPLATE_MESSAGE).not.toMatch(/try again|temporary/i);
	});

	it('keeps the raw text beneath the wording', async () => {
		const { rawProviderError } = await import('./providerError');
		expect(rawProviderError(JINJA)).toBe(JINJA);
	});

	it('leaves a plain 500 and an image error to their own wording', () => {
		const plain = 'API Error: 500 upstream exploded. This is a server-side issue, usually temporary - try again in a moment.';
		expect(isChatTemplateError(plain)).toBe(false);
		expect(providerErrorText(plain)).toBe(plain);
		expect(providerErrorText(LLAMA)).toBe(IMAGE_CAPABILITY_MESSAGE);
	});
});
