import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import { tick } from 'svelte';
import StreamFilterDialog from './StreamFilterDialog.svelte';

// The shared modal's inert page (IMM-2490, IMM-2491 review): content that appears beside it while it is open is
// made inert as it arrives, and everything it made inert is restored on close.
afterEach(() => {
	cleanup();
	document.body.innerHTML = '';
});

const flush = async () => {
	await tick();
	await Promise.resolve();
	await new Promise((r) => setTimeout(r, 0));
};

describe('ModalDialog inert page', () => {
	it('makes content added while open inert, at any level of the path, and restores it on close', async () => {
		const page = document.createElement('main');
		const before = document.createElement('p');
		page.append(before);
		const host = document.createElement('div');
		page.append(host);
		document.body.append(page);
		const view = render(StreamFilterDialog, { target: host, props: { open: false, display: null } });
		await flush();
		expect(document.querySelectorAll('[inert]')).toHaveLength(0);
		await view.rerender({ open: true, display: null });
		await flush();
		expect(before.hasAttribute('inert')).toBe(true);
		// Arrives beside the dialog's own container, and beside the page, while it is open.
		const lateNear = document.createElement('p');
		page.append(lateNear);
		const lateFar = document.createElement('div');
		document.body.append(lateFar);
		await flush();
		expect(lateNear.hasAttribute('inert')).toBe(true);
		expect(lateFar.hasAttribute('inert')).toBe(true);
		expect(host.closest('[inert]')).toBeNull();
		await view.rerender({ open: false, display: null });
		await flush();
		expect(document.querySelectorAll('[inert]')).toHaveLength(0);
		// Closed: nothing new is touched.
		const afterClose = document.createElement('p');
		page.append(afterClose);
		await flush();
		expect(afterClose.hasAttribute('inert')).toBe(false);
	});

	it('leaves alone what was inert before it opened', async () => {
		const page = document.createElement('main');
		const already = document.createElement('p');
		already.setAttribute('inert', '');
		const host = document.createElement('div');
		page.append(already, host);
		document.body.append(page);
		const view = render(StreamFilterDialog, { target: host, props: { open: true, display: null } });
		await flush();
		await view.rerender({ open: false, display: null });
		await flush();
		expect(already.hasAttribute('inert')).toBe(true);
	});
});
