/**
 * A Svelte action that sizes a textarea to its text (IMM-3184): one line when
 * short, growing a line at a time as it is typed, never past maxRows (then it
 * scrolls). Browsers with CSS `field-sizing: content` size it themselves; this
 * keeps the others in step and applies the cap.
 */
export function autosize(el: HTMLTextAreaElement, maxRows = 16) {
	function fit() {
		const style = getComputedStyle(el);
		const line = parseFloat(style.lineHeight) || parseFloat(style.fontSize) * 1.4 || 20;
		const pad = (parseFloat(style.paddingTop) || 0) + (parseFloat(style.paddingBottom) || 0);
		const border = (parseFloat(style.borderTopWidth) || 0) + (parseFloat(style.borderBottomWidth) || 0);
		const max = line * maxRows + pad + border;
		el.style.height = 'auto';
		const want = el.scrollHeight + border;
		el.style.height = `${Math.min(want, max)}px`;
		el.style.overflowY = want > max ? 'auto' : 'hidden';
	}
	fit();
	el.addEventListener('input', fit);
	return {
		update(rows: number) {
			maxRows = rows;
			fit();
		},
		destroy() {
			el.removeEventListener('input', fit);
		}
	};
}
