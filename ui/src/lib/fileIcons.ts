/**
 * Glyphs of the file browser's row actions (IMM-2564): the inner markup of a 24x24 inline SVG drawn with a 2px round
 * stroke, as menuIcons.ts does. The button carries the name (aria-label and title), the glyph only draws it.
 */
export const FILE_ICONS = {
	download: '<path d="M12 4v11"/><path d="M7 11l5 5 5-5"/><path d="M5 20h14"/>',
	rename: '<path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z"/><path d="M13.5 6.5l4 4"/>',
	delete: '<path d="M4 7h16"/><path d="M9 7V4h6v3"/><path d="M6 7l1 13h10l1-13"/><path d="M10 11v6M14 11v6"/>'
} as const;
