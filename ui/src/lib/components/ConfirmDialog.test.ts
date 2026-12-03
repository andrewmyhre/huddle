import { describe, it, expect } from 'vitest';
import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import ConfirmDialog from './ConfirmDialog.svelte';

const children = createRawSnippet(() => ({ render: () => '<p>Body <a href="#x">link</a> <input aria-label="Type" /></p>' }));
const base = { title: 'Remove?', confirmLabel: 'Remove', busyLabel: 'Removing', oncancel: () => {}, onconfirm: () => {}, children };

describe('ConfirmDialog (IMM-2787)', () => {
	it('sends focus to restoreFocus when the opener is gone', () => {
		const opener = document.createElement('button');
		document.body.append(opener);
		opener.focus();
		const fallback = document.createElement('button');
		document.body.append(fallback);
		const { unmount } = render(ConfirmDialog, { ...base, restoreFocus: () => fallback });
		opener.remove();
		unmount();
		expect(document.activeElement).toBe(fallback);
		fallback.remove();
	});

	it('wraps Tab across inputs and links too, not only buttons', () => {
		render(ConfirmDialog, base);
		const dialog = screen.getByRole('alertdialog');
		screen.getByRole('button', { name: 'Remove' }).focus();
		fireEvent.keyDown(dialog, { key: 'Tab' });
		expect(document.activeElement).toBe(screen.getByRole('link', { name: 'link' }));
		screen.getByRole('link', { name: 'link' }).focus();
		fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true });
		expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove' }));
	});

	it('honours danger, confirmDisabled, hideConfirm and cancelLabel', () => {
		render(ConfirmDialog, { ...base, danger: false, confirmDisabled: true, cancelLabel: 'Keep' });
		const remove = screen.getByRole('button', { name: 'Remove' }) as HTMLButtonElement;
		expect(remove.disabled).toBe(true);
		expect(remove.classList.contains('danger')).toBe(false);
		expect(screen.getByRole('button', { name: 'Keep' })).toBeTruthy();
		cleanup();
		render(ConfirmDialog, { ...base, hideConfirm: true });
		expect(screen.queryByRole('button', { name: 'Remove' })).toBeNull();
	});
});
