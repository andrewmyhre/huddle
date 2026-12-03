export type CopyResult = 'ok' | 'unavailable' | 'refused';

/** Writes text to the clipboard. Never throws: 'unavailable' when there is no clipboard, 'refused' when the write is rejected. */
export async function copyText(text: string): Promise<CopyResult> {
	if (typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return 'unavailable';
	try {
		await navigator.clipboard.writeText(text);
		return 'ok';
	} catch {
		return 'refused';
	}
}
