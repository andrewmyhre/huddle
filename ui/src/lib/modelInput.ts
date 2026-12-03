import type { ProjectProviderChoice } from '$lib/api';

/**
 * What a model takes as input (IMM-2718): the answer the server detected for one (provider, model), as a
 * project's providers list serves it. Unknown is the answer when the provider does not say.
 */
export type InputSupport = { images: 'yes' | 'no' | 'unknown'; pdfs: 'yes' | 'no' | 'unknown' };

export const UNKNOWN_SUPPORT: InputSupport = { images: 'unknown', pdfs: 'unknown' };

/** The support of `model` on `provider`; unknown when either is missing or the server has no answer. */
export function inputSupportOf(provider: ProjectProviderChoice | undefined, model: string): InputSupport {
	const c = provider?.model_capabilities?.find((m) => m.model === model);
	return c ? { images: c.images, pdfs: c.pdfs } : UNKNOWN_SUPPORT;
}

const IMAGE_TYPES = ['image/png', 'image/jpeg', 'image/webp', 'image/gif'];

/**
 * The note for a tray whose model cannot read what is in it, or null. It names only a definite no: an unknown
 * model is not accused. The server decides delivery on the same answer, so a file here is never sent to the
 * model as an image or document block; it goes into the working directory as a file instead.
 */
export function unsupportedNote(items: { file: { type: string } }[], support: InputSupport): string | null {
	const images = support.images === 'no' ? items.filter((i) => IMAGE_TYPES.includes(i.file.type)).length : 0;
	const pdfs = support.pdfs === 'no' ? items.filter((i) => i.file.type === 'application/pdf').length : 0;
	const parts: string[] = [];
	if (images > 0) parts.push("This model can't read images");
	if (pdfs > 0) parts.push("This model can't read PDFs");
	if (parts.length === 0) return null;
	const n = images + pdfs;
	return `${parts.join('. ')}. ${n === 1 ? 'The file is' : 'The files are'} sent as ${n === 1 ? 'a file' : 'files'} in the working directory instead.`;
}
