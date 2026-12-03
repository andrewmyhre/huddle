import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import SessionTitle from './SessionTitle.svelte';

// IMM-2610: the session title, editable in place for those who may rename it.

afterEach(cleanup);

// IMM-2646: the title itself is the control, named for what it does; the pencil is an overlay that only focus shows.
const titleButton = () => screen.getByRole('button', { name: /^Rename session/ });
const pencil = () => screen.queryByTestId('title-pencil');

async function edit(text: string) {
	await fireEvent.click(titleButton());
	const field = screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement;
	await fireEvent.input(field, { target: { value: text } });
	return field;
}

describe('SessionTitle', () => {
	describe('untitled (IMM-2669)', () => {
		it('shows the project name in the same heading, named as an untitled session rather than as titled with it', () => {
			render(SessionTitle, { title: '', projectName: 'Web', canRename: true, save: vi.fn() });
			expect(screen.getByRole('heading', { level: 2 }).textContent?.trim()).toBe('Web');
			expect(screen.getByRole('button', { name: 'Rename untitled session (Web)' })).toBeTruthy();
			expect(screen.queryByRole('button', { name: /^Rename session:/ })).toBeNull();
		});

		it('shows the project name as plain text to someone who may not rename', () => {
			render(SessionTitle, { title: '  ', projectName: 'Web', canRename: false, save: vi.fn() });
			expect(screen.getByRole('heading', { level: 2 }).textContent?.trim()).toBe('Web');
			expect(screen.queryByRole('button')).toBeNull();
		});

		it('treats a whitespace-only title as untitled', async () => {
			const save = vi.fn().mockResolvedValue(undefined);
			render(SessionTitle, { title: '  ', projectName: 'Web', canRename: true, save });
			await fireEvent.click(screen.getByRole('button', { name: 'Rename untitled session (Web)' }));
			const field = screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement;
			expect(field.value).toBe('');
			await fireEvent.keyDown(field, { key: 'Enter' });
			await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
			expect(screen.queryByRole('alert')).toBeNull();
			expect(save).not.toHaveBeenCalled();
		});

		it('is named without a project when none is known', () => {
			render(SessionTitle, { title: '', canRename: true, save: vi.fn() });
			expect(screen.getByRole('button', { name: 'Rename untitled session' })).toBeTruthy();
		});

		it('starts a rename from an empty field, not the project name', async () => {
			render(SessionTitle, { title: '', projectName: 'Web', canRename: true, save: vi.fn() });
			await fireEvent.click(screen.getByRole('button', { name: /^Rename untitled session/ }));
			expect((screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement).value).toBe('');
		});

		it('saves nothing on an empty title, on Escape, or on leaving the empty field, and says nothing', async () => {
			const save = vi.fn().mockResolvedValue(undefined);
			render(SessionTitle, { title: '', projectName: 'Web', canRename: true, save });
			await fireEvent.click(screen.getByRole('button', { name: /^Rename untitled session/ }));
			const field = screen.getByRole('textbox', { name: 'Session title' });
			await fireEvent.keyDown(field, { key: 'Enter' });
			await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
			expect(screen.queryByRole('alert')).toBeNull();
			await fireEvent.click(screen.getByRole('button', { name: /^Rename untitled session/ }));
			await fireEvent.keyDown(screen.getByRole('textbox', { name: 'Session title' }), { key: 'Escape' });
			await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
			expect(screen.getByRole('heading', { level: 2 }).textContent?.trim()).toBe('Web');
			expect(save).not.toHaveBeenCalled();
		});

		it('saves a title typed into the empty field', async () => {
			const save = vi.fn().mockResolvedValue(undefined);
			render(SessionTitle, { title: '', projectName: 'Web', canRename: true, save });
			await fireEvent.click(screen.getByRole('button', { name: /^Rename untitled session/ }));
			const field = screen.getByRole('textbox', { name: 'Session title' });
			await fireEvent.input(field, { target: { value: ' Fix it ' } });
			await fireEvent.keyDown(field, { key: 'Enter' });
			await waitFor(() => expect(save).toHaveBeenCalledWith('Fix it'));
		});

		it('leaves a titled session unchanged even when a project name is given', async () => {
			render(SessionTitle, { title: 'Fix the build', projectName: 'Web', canRename: true, save: vi.fn() });
			expect(screen.getByRole('heading', { level: 2 }).textContent?.trim()).toBe('Fix the build');
			await fireEvent.click(screen.getByRole('button', { name: 'Rename session: Fix the build' }));
			expect((screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement).value).toBe('Fix the build');
		});
	});

	it('shows the plain heading and no control to someone who may not rename', () => {
		render(SessionTitle, { title: 'Fix the build', canRename: false, save: vi.fn() });
		expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('Fix the build');
		expect(screen.queryByRole('button')).toBeNull();
		expect(pencil()).toBeNull();
	});

	it('names the title control for what it does, and is reachable by keyboard', () => {
		render(SessionTitle, { title: 'Fix the build', canRename: true, save: vi.fn() });
		const b = titleButton();
		expect(b.getAttribute('aria-label')).toBe('Rename session: Fix the build');
		expect(b.tabIndex).toBe(0);
		expect(b.textContent?.trim()).toBe('Fix the build');
		expect(screen.getByRole('heading', { level: 2 }).textContent?.trim()).toBe('Fix the build');
	});

	it('shows no pencil until the title has focus, and hides it again on blur', async () => {
		render(SessionTitle, { title: 'Fix the build', canRename: true, save: vi.fn() });
		expect(pencil()).toBeNull();
		await fireEvent.focus(titleButton());
		expect(pencil()).not.toBeNull();
		expect(pencil()?.getAttribute('aria-hidden')).toBe('true');
		await fireEvent.blur(titleButton());
		expect(pencil()).toBeNull();
	});

	it('keeps the pencil over the field while editing and drops it when the edit ends', async () => {
		const save = vi.fn().mockResolvedValue(undefined);
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('New');
		expect(pencil()).not.toBeNull();
		await fireEvent.blur(field);
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		await fireEvent.blur(titleButton());
		expect(pencil()).toBeNull();
	});

	it('opens a field holding the title from the title control', async () => {
		render(SessionTitle, { title: 'Fix the build', canRename: true, save: vi.fn() });
		await fireEvent.click(titleButton());
		const field = screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement;
		expect(field.value).toBe('Fix the build');
		expect(field.maxLength).toBe(200);
		expect(document.activeElement).toBe(field);
	});

	it('saves the trimmed title on Enter and returns to the heading with focus back on the title', async () => {
		const save = vi.fn().mockResolvedValue(undefined);
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('  New name  ');
		await fireEvent.keyDown(field, { key: 'Enter' });
		await waitFor(() => expect(save).toHaveBeenCalledWith('New name'));
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(document.activeElement).toBe(titleButton());
	});

	it('saves on blur', async () => {
		const save = vi.fn().mockResolvedValue(undefined);
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('Blurred');
		await fireEvent.blur(field);
		await waitFor(() => expect(save).toHaveBeenCalledWith('Blurred'));
	});

	it('cancels on Escape without saving, even though removing the field blurs it', async () => {
		const save = vi.fn().mockResolvedValue(undefined);
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('Never saved');
		await fireEvent.keyDown(field, { key: 'Escape' });
		await fireEvent.blur(field);
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(save).not.toHaveBeenCalled();
		expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('Old');
	});

	it('calls save once when Enter is followed by the blur that leaves the field, while the save is pending', async () => {
		let finish!: () => void;
		const save = vi.fn().mockReturnValue(new Promise<void>((r) => (finish = r)));
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('New');
		await fireEvent.keyDown(field, { key: 'Enter' });
		await fireEvent.blur(field);
		expect(save).toHaveBeenCalledTimes(1);
		finish();
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(save).toHaveBeenCalledTimes(1);
	});

	it('puts focus back on the title after Enter or Escape, but not after leaving the field by blur', async () => {
		const save = vi.fn().mockResolvedValue(undefined);
		render(SessionTitle, { title: 'Old', canRename: true, save });
		// Escape: back on the title.
		let field = await edit('Never saved');
		await fireEvent.keyDown(field, { key: 'Escape' });
		await waitFor(() => expect(document.activeElement).toBe(titleButton()));
		// Blur with a change: saved, and focus stays where the person went (nowhere here).
		(document.activeElement as HTMLElement).blur();
		field = await edit('Blurred');
		field.blur();
		await waitFor(() => expect(save).toHaveBeenCalledWith('Blurred'));
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(document.activeElement).not.toBe(titleButton());
		// Blur with no change: also not pulled back.
		field = await edit('Old');
		field.blur();
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(document.activeElement).not.toBe(titleButton());
	});

	it('does not call save for an unchanged title', async () => {
		const save = vi.fn();
		render(SessionTitle, { title: 'Same', canRename: true, save });
		const field = await edit(' Same ');
		await fireEvent.keyDown(field, { key: 'Enter' });
		await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull());
		expect(save).not.toHaveBeenCalled();
	});

	it('says an empty title is refused, and keeps the field open without calling save', async () => {
		const save = vi.fn();
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('   ');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect((await screen.findByRole('alert')).textContent).toBe('A title is required.');
		expect(save).not.toHaveBeenCalled();
		expect(screen.getByRole('textbox', { name: 'Session title' })).toBeTruthy();
	});

	it('refuses a title with a control character or over 200 characters before asking the server', async () => {
		const save = vi.fn();
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('a\u0000b');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect((await screen.findByRole('alert')).textContent).toContain('at most 200');
		await fireEvent.input(field, { target: { value: 'x'.repeat(201) } });
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect(save).not.toHaveBeenCalled();
	});

	it("shows the server's refusal inline and stays editing", async () => {
		const save = vi.fn().mockRejectedValue(new Error('You do not have permission to do that.'));
		render(SessionTitle, { title: 'Old', canRename: true, save });
		const field = await edit('Nope');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to do that.');
		const still = screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement;
		expect(still.value).toBe('Nope');
		expect(still.getAttribute('aria-invalid')).toBe('true');
	});
});
