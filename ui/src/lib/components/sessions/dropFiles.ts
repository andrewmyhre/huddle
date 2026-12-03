/** Files from a drag or a paste (IMM-2717). Fed to AttachmentTray.add(), the same function the paperclip uses. */

/** True when the drag carries files (a text or link drag does not, and is left alone). */
export function hasFiles(dt: DataTransfer | null | undefined): boolean {
	return !!dt && Array.from(dt.types ?? []).includes('Files');
}

export const MAX_WALK = 200;

type Entry = {
	isFile: boolean;
	isDirectory: boolean;
	file?: (ok: (f: File) => void, err: (e: unknown) => void) => void;
	createReader?: () => { readEntries: (ok: (e: Entry[]) => void, err: (e: unknown) => void) => void };
};

async function walk(entry: Entry, out: File[], st: { truncated: boolean }): Promise<boolean> {
	if (out.length >= MAX_WALK) {
		st.truncated = true;
		return true;
	}
	try {
		if (entry.isFile && entry.file) {
			out.push(await new Promise<File>((ok, err) => entry.file!(ok, err)));
			return true;
		}
		if (entry.isDirectory && entry.createReader) {
			const reader = entry.createReader();
			for (;;) {
				const batch = await new Promise<Entry[]>((ok, err) => reader.readEntries(ok, err));
				if (batch.length === 0) return true;
				for (const e of batch) await walk(e, out, st);
			}
		}
	} catch {
		return false;
	}
	return true;
}

/**
 * The files of a drop, with folders opened where the browser exposes them. `folders` counts dropped folders that
 * could not be read (the tray then says folders cannot be attached). Items must be read synchronously, so this
 * collects them before its first await.
 */
export async function filesFromDrop(dt: DataTransfer): Promise<{ files: File[]; folders: number; truncated: boolean }> {
	const files: File[] = [];
	const entries: Entry[] = [];
	let plain: File[] = [];
	const items = Array.from(dt.items ?? []).filter((i) => i.kind === 'file');
	for (const item of items) {
		const entry = (item as DataTransferItem & { webkitGetAsEntry?: () => Entry | null }).webkitGetAsEntry?.() ?? null;
		if (entry) entries.push(entry);
		else {
			const f = item.getAsFile();
			if (f) plain.push(f);
		}
	}
	if (items.length === 0) plain = Array.from(dt.files ?? []);
	files.push(...plain);
	let folders = 0;
	const st = { truncated: false };
	for (const e of entries) {
		if (e.isDirectory) {
			const before = files.length;
			const ok = await walk(e, files, st);
			if (!ok || files.length === before) folders++;
		} else if (!(await walk(e, files, st))) folders++;
	}
	return { files, folders, truncated: st.truncated };
}

/** Whether clipboard HTML holds any text once its tags, comments, styles and blank space are taken away. */
export function htmlHasText(html: string): boolean {
	return (
		html
			.replace(/<!--[\s\S]*?-->/g, '')
			.replace(/<(style|script|head|title)[\s\S]*?<\/\1\s*>/gi, '')
			.replace(/<[^>]*>/g, '')
			.replace(/&nbsp;|&#160;|\s/gi, '').length > 0
	);
}

/** The files on the clipboard (a pasted image or file), else an empty list so a text paste goes through. */
export function filesFromPaste(dt: DataTransfer | null | undefined): File[] {
	if (!dt) return [];
	// Excel, Word and Numbers put a picture of the cells beside their text: the text is what was meant.
	const types = Array.from(dt.types ?? []);
	if (types.includes('text/plain')) return [];
	const files = Array.from(dt.items ?? [])
		.filter((i) => i.kind === 'file')
		.map((i) => i.getAsFile())
		.filter((f): f is File => !!f);
	// HTML with no text beside it is a spreadsheet's markup, unless all it carries is a copied picture (a browser's "Copy image"): that is the image.
	// Markup that also carries words is text the person meant, and the editor reads it: it is never taken for a picture and dropped.
	if (types.includes('text/html')) {
		const html = dt.getData('text/html');
		if (!(files.length > 0 && files.every((f) => f.type.startsWith('image/')) && /<img[\s>]/i.test(html) && !htmlHasText(html))) return [];
	}
	return files;
}
