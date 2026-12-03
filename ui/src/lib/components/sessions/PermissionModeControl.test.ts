import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import PermissionModeControl from './PermissionModeControl.svelte';
import { ApiError } from '$lib/api';

afterEach(cleanup);

const ASK = { name: 'Permission mode: Manual' };
const AUTO = { name: 'Permission mode: Auto' };
const EDITS = { name: 'Permission mode: Auto-accept edits' };

describe('the permission mode control in the status row (IMM-2581, IMM-2586)', () => {
	it('disables Auto and Auto-accept edits with a hint when the caller may not hold them (IMM-2928)', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'ask', title: 'T', locked: true, onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		const dialog = screen.getByRole('dialog', { name: 'Permission mode for T' });
		const auto = within(dialog).getByRole('button', { name: 'Turn on Auto' }) as HTMLButtonElement;
		const edits = within(dialog).getByRole('button', { name: 'Auto-accept edits' }) as HTMLButtonElement;
		expect(auto.disabled).toBe(true);
		expect(edits.disabled).toBe(true);
		expect(within(dialog).getByTestId('permission-mode-hint').textContent).toContain('do not have permission');
		await fireEvent.click(auto);
		expect(onset).not.toHaveBeenCalled();
	});

	it('offers both when the caller may hold them, with no hint', async () => {
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset: vi.fn() });
		await fireEvent.click(screen.getByRole('button', ASK));
		const dialog = screen.getByRole('dialog', { name: 'Permission mode for T' });
		expect((within(dialog).getByRole('button', { name: 'Turn on Auto' }) as HTMLButtonElement).disabled).toBe(false);
		expect((within(dialog).getByRole('button', { name: 'Auto-accept edits' }) as HTMLButtonElement).disabled).toBe(false);
		expect(within(dialog).queryByTestId('permission-mode-hint')).toBeNull();
	});

	it('says when a default was capped to Manual, and not otherwise', async () => {
		render(PermissionModeControl, { mode: 'ask', title: 'T', capped: true, locked: true, onset: vi.fn() });
		expect(screen.getByRole('button', { name: 'Permission mode: Manual (Auto needs permission)' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: /Manual \(Auto needs permission\)/ }));
		expect(screen.getByRole('dialog').textContent).toContain('Now: Manual (Auto needs permission).');
		cleanup();
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset: vi.fn() });
		expect(screen.getByRole('button', ASK)).toBeTruthy();
		expect(screen.queryByRole('button', { name: /needs permission/ })).toBeNull();
	});

	it('shows nothing until the mode has been read', () => {
		render(PermissionModeControl, { title: 'T', onset: vi.fn() });
		expect(screen.queryByTestId('permission-mode')).toBeNull();
	});

	it('is one icon button named for the mode, with no Auto marker in Manual', () => {
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset: vi.fn() });
		expect(screen.queryByTestId('auto-badge')).toBeNull();
		const b = screen.getByRole('button', ASK);
		expect(b.querySelector('svg')).toBeTruthy();
		expect(b.textContent?.trim()).toBe('');
	});

	it('is named Auto and shows the Auto chip whenever Auto is on', () => {
		render(PermissionModeControl, { mode: 'auto', title: 'T', onset: vi.fn() });
		expect(screen.getByRole('button', AUTO)).toBeTruthy();
		expect(screen.getByTestId('auto-badge').getAttribute('aria-label')).toContain('Auto');
	});

	it('keeps the chip but no button where the toggle is not offered', () => {
		render(PermissionModeControl, { mode: 'auto', title: 'T', toggle: false, onset: vi.fn() });
		expect(screen.getByTestId('auto-badge').getAttribute('aria-label')).toContain('Auto');
		expect(screen.queryByRole('button')).toBeNull();
	});

	it('asks before turning Auto on, says what it does, and sends nothing on Done', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		expect(onset).not.toHaveBeenCalled();
		const dialog = screen.getByRole('dialog', { name: 'Permission mode for T' });
		expect(dialog.textContent).toMatch(/allows every tool call/);
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }));
		expect(onset).not.toHaveBeenCalled();
	});

	it('turns Auto on only after the confirm', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		await waitFor(() => expect(onset).toHaveBeenCalledWith('auto'));
	});

	it('turns Auto off in one tap, with no confirm', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'auto', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', AUTO));
		await waitFor(() => expect(onset).toHaveBeenCalledWith('ask'));
		expect(screen.queryByRole('dialog')).toBeNull();
	});

	it('says a refusal in the confirm and keeps it open so nothing looks changed', async () => {
		const onset = vi.fn().mockRejectedValue(new ApiError(403, 'PUT x'));
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
		expect(screen.queryByTestId('auto-badge')).toBeNull();
		expect(screen.getByRole('dialog', { name: 'Permission mode for T' })).toBeTruthy();
	});

	it('says a refusal to turn Auto off in the row', async () => {
		const onset = vi.fn().mockRejectedValue(new ApiError(403, 'PUT x'));
		render(PermissionModeControl, { mode: 'auto', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', AUTO));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
	});

	it('clears a refusal when the person starts again', async () => {
		const onset = vi.fn().mockRejectedValue(new ApiError(403, 'PUT x'));
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		await screen.findByRole('alert');
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		await fireEvent.click(screen.getByRole('button', ASK));
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('offers Auto-accept edits from Ask and sets it with one tap, no Auto confirm text needed', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset });
		await fireEvent.click(screen.getByRole('button', ASK));
		const dialog = screen.getByRole('dialog', { name: 'Permission mode for T' });
		expect(dialog.textContent).toMatch(/file edits inside the working directory/);
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Auto-accept edits' }));
		await waitFor(() => expect(onset).toHaveBeenCalledWith('accept_edits'));
	});

	it('is named for Auto-accept edits, shows its own chip (not the Auto one), and offers Ask and Auto', async () => {
		const onset = vi.fn().mockResolvedValue({});
		render(PermissionModeControl, { mode: 'accept_edits', title: 'T', onset });
		expect(screen.getByTestId('edits-badge').getAttribute('aria-label')).toContain('Auto-accept edits');
		expect(screen.queryByTestId('auto-badge')).toBeNull();
		await fireEvent.click(screen.getByRole('button', EDITS));
		const dialog = screen.getByRole('dialog', { name: 'Permission mode for T' });
		expect(within(dialog).queryByRole('button', { name: 'Auto-accept edits' })).toBeNull();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Ask before each tool call' }));
		await waitFor(() => expect(onset).toHaveBeenCalledWith('ask'));
		await fireEvent.click(screen.getByRole('button', EDITS));
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		await waitFor(() => expect(onset).toHaveBeenCalledWith('auto'));
	});

	it('keeps the Auto-accept edits chip where the toggle is not offered', () => {
		render(PermissionModeControl, { mode: 'accept_edits', title: 'T', toggle: false, onset: vi.fn() });
		expect(screen.getByTestId('edits-badge').getAttribute('aria-label')).toContain('Auto-accept edits');
		expect(screen.queryByRole('button')).toBeNull();
	});
});

describe('the one merged control, icon only (IMM-2868)', () => {
	it('shows no visible text in any mode, and one button', () => {
		for (const mode of ['ask', 'auto', 'accept_edits'] as const) {
			const r = render(PermissionModeControl, { mode, title: 'T', onset: vi.fn() });
			expect(screen.getAllByRole('button')).toHaveLength(1);
			expect(r.container.querySelector('button')!.textContent?.trim()).toBe('');
			r.unmount();
		}
	});

	it('Auto: ticked shield in the active tone, named Auto', () => {
		render(PermissionModeControl, { mode: 'auto', title: 'T', onset: vi.fn() });
		const b = screen.getByRole('button', AUTO);
		expect(b.classList.contains('on')).toBe(true);
		expect(b.querySelectorAll('svg path')).toHaveLength(2);
		expect(b.getAttribute('title')).toContain('Permission mode: Auto');
		expect(screen.getByTestId('auto-badge')).toBe(b);
	});

	it('Manual: plain shield, not active, named Manual, with Manual in the tooltip', () => {
		render(PermissionModeControl, { mode: 'ask', title: 'T', onset: vi.fn() });
		const b = screen.getByRole('button', ASK);
		expect(b.classList.contains('on')).toBe(false);
		expect(b.classList.contains('half')).toBe(false);
		expect(b.querySelectorAll('svg path')).toHaveLength(1);
		expect(b.getAttribute('title')).toContain('Permission mode: Manual');
		expect(screen.queryByText('Ask')).toBeNull();
	});

	it('the three states have three different icons', () => {
		const counts: string[] = [];
		for (const mode of ['ask', 'auto', 'accept_edits'] as const) {
			const r = render(PermissionModeControl, { mode, title: 'T', onset: vi.fn() });
			counts.push([...r.container.querySelectorAll('svg path')].map((p) => p.getAttribute('d')).join('|'));
			r.unmount();
		}
		expect(new Set(counts).size).toBe(3);
	});

	it('Auto edits: half-ticked shield in the same active tone', () => {
		render(PermissionModeControl, { mode: 'accept_edits', title: 'T', onset: vi.fn() });
		const b = screen.getByRole('button', EDITS);
		expect(b.classList.contains('half')).toBe(true);
		expect(b.classList.contains('on')).toBe(false);
	});

	it('draws no fill behind the icon, and the active tone is a token that clears 3:1 on the page in both themes', () => {
		const css = readFileSync('src/lib/components/sessions/PermissionModeControl.svelte', 'utf8').split('<style>')[1];
		expect(css).toMatch(/\.icon\.on,\s*\.icon\.half\s*{[^}]*color:\s*var\(--tone-amber\)/);
		expect(css).not.toMatch(/\.icon[^{]*{[^}]*background:\s*var/);
		expect(css).toMatch(/\.icon\s*{[^}]*color:\s*var\(--ink-dim\)/);
		const app = readFileSync('src/app.css', 'utf8');
		const pair = (n: string) => app.match(new RegExp(`--${n}:\\s*light-dark\\((#[0-9a-f]{6}),\\s*(#[0-9a-f]{6})\\)`))!;
		const lum = (h: string) => {
			const c = [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
			return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
		};
		const ratio = (a: string, b: string) => (Math.max(lum(a), lum(b)) + 0.05) / (Math.min(lum(a), lum(b)) + 0.05);
		const tone = pair('tone-amber'), page = pair('page');
		expect(ratio(tone[1], page[1])).toBeGreaterThanOrEqual(3);
		expect(ratio(tone[2], page[2])).toBeGreaterThanOrEqual(3);
	});
});
