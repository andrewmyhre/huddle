import { describe, expect, it } from 'vitest';
import { inputSupportOf, unsupportedNote, UNKNOWN_SUPPORT } from './modelInput';
import type { ProjectProviderChoice } from '$lib/api';

const provider = {
	id: 'p',
	name: 'P',
	accepts_temperature: true,
	models: ['a', 'b'],
	model_capabilities: [
		{ model: 'a', images: 'yes', pdfs: 'no', source: 'detected' },
		{ model: 'b', images: 'no', pdfs: 'no', source: 'error' }
	]
} as ProjectProviderChoice;

describe('inputSupportOf (IMM-2718)', () => {
	it('reads the model of the provider, and is unknown for anything missing', () => {
		expect(inputSupportOf(provider, 'a')).toEqual({ images: 'yes', pdfs: 'no' });
		expect(inputSupportOf(provider, 'b')).toEqual({ images: 'no', pdfs: 'no' });
		expect(inputSupportOf(provider, 'zzz')).toEqual(UNKNOWN_SUPPORT);
		expect(inputSupportOf(undefined, 'a')).toEqual(UNKNOWN_SUPPORT);
		expect(inputSupportOf({ ...provider, model_capabilities: undefined }, 'a')).toEqual(UNKNOWN_SUPPORT);
	});
});

describe('unsupportedNote', () => {
	const png = { file: { type: 'image/png' } };
	const pdf = { file: { type: 'application/pdf' } };
	it('counts the files, in the plural too', () => {
		expect(unsupportedNote([png, png], { images: 'no', pdfs: 'yes' })).toBe(
			"This model can't read images. The files are sent as files in the working directory instead."
		);
		expect(unsupportedNote([png, pdf], { images: 'no', pdfs: 'no' })).toBe(
			"This model can't read images. This model can't read PDFs. The files are sent as files in the working directory instead."
		);
	});
	it('names only a definite no: an unknown or a yes is not accused', () => {
		for (const v of ['unknown', 'yes'] as const) {
			expect(unsupportedNote([png, pdf], { images: v, pdfs: v })).toBeNull();
		}
		expect(unsupportedNote([png, pdf], { images: 'unknown', pdfs: 'no' })).toBe(
			"This model can't read PDFs. The file is sent as a file in the working directory instead."
		);
		expect(unsupportedNote([png, pdf], { images: 'no', pdfs: 'unknown' })).toBe(
			"This model can't read images. The file is sent as a file in the working directory instead."
		);
	});
	it('is null with nothing to note', () => {
		expect(unsupportedNote([], { images: 'no', pdfs: 'no' })).toBeNull();
		expect(unsupportedNote([pdf], { images: 'no', pdfs: 'yes' })).toBeNull();
	});
});
