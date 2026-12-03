/**
 * The files of a drop, with folders told apart (IMM-2431, shared with the chat drop of IMM-2433).
 * A dropped folder has a File too, which would only fail on read, so it is counted, not returned.
 */
export function filesOfDrop(dt: DataTransfer | null | undefined): { files: File[]; folders: number } {
	const files: File[] = [];
	let folders = 0;
	if (dt?.items && dt.items.length > 0) {
		// webkitGetAsEntry says a dropped folder is one.
		for (const item of Array.from(dt.items)) {
			if (item.kind !== 'file') continue;
			if ((item as DataTransferItem & { webkitGetAsEntry?: () => { isDirectory: boolean } | null }).webkitGetAsEntry?.()?.isDirectory) folders++;
			else {
				const f = item.getAsFile();
				if (f) files.push(f);
			}
		}
	} else {
		// No items API: a folder shows up as a File with no size and no type.
		for (const f of Array.from(dt?.files ?? [])) {
			if (f.size === 0 && f.type === '' && !f.name.includes('.')) folders++;
			else files.push(f);
		}
	}
	return { files, folders };
}
