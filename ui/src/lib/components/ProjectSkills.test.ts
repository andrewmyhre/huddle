import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectSkills from './ProjectSkills.svelte';
import { ApiError } from '$lib/api';
import { skillsRegistry, type EffectiveSkill, type Skill, type SkillsRegistry } from '$lib/api/skills';

// The Skills tab at each tier (IMM-2880, epic IMM-2875): one component over a
// registry, like the MCP servers tab. The registry is replaced here; its own
// calls are tested in api/skills.test.ts.

vi.mock('$lib/api/skills', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, skillsRegistry: vi.fn() };
});
Element.prototype.scrollIntoView = vi.fn();

const registryMock = vi.mocked(skillsRegistry);
const PROJECT = '33333333-3333-4333-8333-333333333333';

const own = (over: Partial<Skill> = {}): Skill => ({
	id: 'a1',
	name: 'pdf',
	description: 'Work with PDF files',
	tier: 'project',
	file_count: 3,
	size_bytes: 2048,
	sha256: 'ab',
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-28T00:00:00Z',
	updated_at: '2026-11-28T00:00:00Z',
	...over
});
const eff = (over: Partial<EffectiveSkill> = {}): EffectiveSkill => ({
	id: 'e1',
	name: 'wiki',
	description: 'Search the wiki',
	tier: 'organization',
	file_count: 1,
	size_bytes: 100,
	sha256: 'cd',
	updated_at: '2026-11-28T00:00:00Z',
	switched_off: false,
	...over
});

function stub(over: Partial<SkillsRegistry> = {}): SkillsRegistry {
	const reg: SkillsRegistry = {
		path: '/x',
		list: vi.fn(async () => [own()]),
		upload: vi.fn(async () => own({ name: 'fresh' })),
		replace: vi.fn(async () => own()),
		remove: vi.fn(async () => undefined),
		effective: vi.fn(async () => [eff(), eff({ id: 'e2', name: 'docs', tier: 'install', switched_off: true }), eff({ id: 'p1', name: 'mine', tier: 'project' })]),
		setUse: vi.fn(async (id, use) => eff({ id, switched_off: !use })),
		...over
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

const zip = (name = 'pdf.zip', size = 4) => new File([new Uint8Array(size)], name, { type: 'application/zip' });
async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Skills' });
	return within(list).getByText(name, { selector: 'code' }).closest('li') as HTMLElement;
}
const names = (el: HTMLElement) => within(el).queryAllByRole('button').map((b) => b.textContent?.trim());
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

beforeEach(() => {
	vi.clearAllMocks();
});
afterEach(cleanup);

describe('a tier’s own skills (organization and install)', () => {
	it('lists name, description, file count and size, over the organization registry', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		const r = await row('pdf');
		expect(r.textContent).toContain('Work with PDF files');
		expect(r.textContent).toContain('3 files · 2.0 KiB');
		expect(registryMock).toHaveBeenCalledWith({ tier: 'organization', id: 'acme' });
		expect(reg.list).toHaveBeenCalled();
		expect(reg.effective).not.toHaveBeenCalled();
	});

	it('says a single file in the singular, and an empty tier in words', async () => {
		stub({ list: vi.fn(async () => [own({ file_count: 1 })]) });
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		expect((await row('pdf')).textContent).toContain('1 file ·');
		cleanup();
		stub({ list: vi.fn(async () => []) });
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		expect(await screen.findByText('No skills yet.')).toBeTruthy();
	});

	it('links the download to the tier’s bundle route', async () => {
		stub();
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		const link = within(await row('pdf')).getByRole('link', { name: /Download/ });
		expect(link.getAttribute('href')).toBe('/api/v1/admin/skills/a1/bundle');
		expect(link.hasAttribute('download')).toBe(true);
	});

	it('shows a failed list in words', async () => {
		stub({ list: vi.fn(async () => { throw problem(403); }) });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to see this organization’s skills.');
	});
});

describe('read-only without permission', () => {
	it('lists and offers download, with no upload form, replace, delete or switch', async () => {
		stub();
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: false });
		const r = await row('pdf');
		expect(within(r).getByRole('link', { name: /Download/ })).toBeTruthy();
		expect(names(r)).toEqual([]);
		expect(within(r).queryByLabelText(/Replace the bundle/)).toBeNull();
		expect(screen.queryByRole('form', { name: 'Add a skill' })).toBeNull();
	});

	it('shows the project’s inherited rows with no switch', async () => {
		stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: false });
		const r = await row('wiki');
		expect(within(r).queryByRole('checkbox')).toBeNull();
		expect(within(await row('mine')).queryByRole('button')).toBeNull();
	});
});

describe('upload', () => {
	it('sends the chosen zip and reloads with a notice', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await row('pdf');
		const file = zip('fresh.zip');
		await fireEvent.change(screen.getByLabelText('Skill zip'), { target: { files: [file] } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add skill' }));
		await waitFor(() => expect(reg.upload).toHaveBeenCalledWith(file));
		expect((await screen.findByRole('status')).textContent).toBe('fresh added.');
		expect(reg.list).toHaveBeenCalledTimes(2);
	});

	it('asks for a file before sending anything', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		await row('pdf');
		await fireEvent.click(screen.getByRole('button', { name: 'Add skill' }));
		expect(screen.getByText('Choose the zip of the skill’s folder.')).toBeTruthy();
		expect(reg.upload).not.toHaveBeenCalled();
	});

	it('refuses a zip over 8 MiB without sending it', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		await row('pdf');
		await fireEvent.change(screen.getByLabelText('Skill zip'), { target: { files: [zip('big.zip', 8 * 1024 * 1024 + 1)] } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add skill' }));
		expect(screen.getByText(/too large.*at most 8 MiB/)).toBeTruthy();
		expect(reg.upload).not.toHaveBeenCalled();
	});

	it.each([
		[400, 'SKILL.md is missing', 'That zip is not a valid skill: SKILL.md is missing'],
		[413, undefined, 'That file is too large. A skill zip can be at most 8 MiB.'],
		[409, 'a skill with that name already exists in this tier', 'A skill with that name already exists here. Replace that skill instead, or change the name in SKILL.md.'],
		[403, undefined, 'You do not have permission to add the installation’s skills.']
	])('shows a %s in plain words', async (status, detail, text) => {
		stub({ upload: vi.fn(async () => { throw problem(status, detail); }) });
		render(ProjectSkills, { scope: { tier: 'install' }, canManage: true });
		await row('pdf');
		await fireEvent.change(screen.getByLabelText('Skill zip'), { target: { files: [zip()] } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add skill' }));
		expect((await screen.findAllByRole('alert')).map((a) => a.textContent)).toContain(text);
	});
});

describe('replace the bundle', () => {
	const chosen = async (file: File) => fireEvent.change(await screen.findByLabelText('Replace the bundle of pdf'), { target: { files: [file] } });

	it('replaces without rename when the name matches', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		const file = zip();
		await chosen(file);
		await waitFor(() => expect(reg.replace).toHaveBeenCalledWith('a1', file, false));
		expect((await screen.findByRole('status')).textContent).toBe('pdf replaced.');
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('asks before a replace that renames, and sends rename=true only once confirmed', async () => {
		const replace = vi.fn(async (_id: string, _f: File, rename: boolean) => {
			if (!rename) throw problem(409, 'the bundle’s SKILL.md names a different skill than this one; pass rename=true');
			return own({ name: 'pdf-tools' });
		});
		stub({ replace });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		const file = zip('pdf-tools.zip');
		await chosen(file);
		const dialog = await screen.findByRole('alertdialog', { name: 'Rename pdf?' });
		expect(dialog.textContent).toContain('names a different skill than pdf');
		expect(replace).toHaveBeenCalledTimes(1);
		expect(replace).toHaveBeenLastCalledWith('a1', file, false);
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Replace and rename' }));
		await waitFor(() => expect(replace).toHaveBeenLastCalledWith('a1', file, true));
		expect((await screen.findByRole('status')).textContent).toBe('pdf was replaced and is now pdf-tools.');
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('sends nothing more when the rename is cancelled', async () => {
		const replace = vi.fn(async () => { throw problem(409, 'names a different skill'); });
		stub({ replace });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await chosen(zip());
		const dialog = await screen.findByRole('alertdialog');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(replace).toHaveBeenCalledTimes(1);
	});

	it('shows a 409 for a taken name in words, with no rename question', async () => {
		stub({ replace: vi.fn(async () => { throw problem(409, 'a skill with that name already exists in this tier'); }) });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await chosen(zip());
		expect((await screen.findByRole('alert')).textContent).toContain('already exists here');
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('shows a 400 and a 413 in words', async () => {
		stub({ replace: vi.fn(async () => { throw problem(400, 'too many files'); }) });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await chosen(zip());
		expect((await screen.findByRole('alert')).textContent).toBe('That zip is not a valid skill: too many files');
	});
});

describe('delete', () => {
	it('confirms, then deletes and reloads', async () => {
		const reg = stub();
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await fireEvent.click(within(await row('pdf')).getByRole('button', { name: /Delete/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Delete pdf?' });
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('a1'));
		expect((await screen.findByRole('status')).textContent).toBe('pdf deleted.');
	});

	it('deletes nothing when cancelled, and shows a refusal in words', async () => {
		const reg = stub({ remove: vi.fn(async () => { throw problem(403); }) });
		render(ProjectSkills, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await fireEvent.click(within(await row('pdf')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(await row('pdf')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to delete this organization’s skills.');
	});
});

describe('a project’s effective set', () => {
	it('lists inherited skills with their tier, and the project’s own with none', async () => {
		const reg = stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		expect(registryMock).toHaveBeenCalledWith({ tier: 'project', id: PROJECT });
		expect(reg.effective).toHaveBeenCalled();
		expect(within(await row('wiki')).getByText('Organization')).toBeTruthy();
		expect(within(await row('docs')).getByText('Install')).toBeTruthy();
		expect(within(await row('mine')).queryByText('Organization')).toBeNull();
		expect(within(await row('mine')).queryByText('Install')).toBeNull();
	});

	it('gives an inherited skill a switch and no replace or delete; an own one the reverse', async () => {
		stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		const inherited = await row('wiki');
		expect(within(inherited).getByRole('checkbox', { name: /Use in this project/ })).toBeTruthy();
		expect(within(inherited).queryByLabelText(/Replace the bundle/)).toBeNull();
		expect(names(inherited)).toEqual([]);
		const mine = await row('mine');
		expect(within(mine).queryByRole('checkbox')).toBeNull();
		expect(names(mine)).toHaveLength(1);
		expect(within(mine).getByRole('button', { name: 'Delete mine' })).toBeTruthy();
		expect(within(mine).getByLabelText('Replace the bundle of mine')).toBeTruthy();
	});

	it('shows a switched-off inherited skill as off, switch unticked, with no download but a hint', async () => {
		// The effective-skills bundle route 404s a switched-off skill (IMM-2887),
		// so the tab says what to do instead of linking a 404.
		stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		const off = await row('docs');
		expect(within(off).getByText('Off in this project')).toBeTruthy();
		expect((within(off).getByRole('checkbox') as HTMLInputElement).checked).toBe(false);
		expect(within(off).queryByRole('link')).toBeNull();
		expect(within(off).getByText('Switch it on to download it.')).toBeTruthy();
		expect((within(await row('wiki')).getByRole('checkbox') as HTMLInputElement).checked).toBe(true);
		expect(within(await row('wiki')).queryByText('Switch it on to download it.')).toBeNull();
	});

	it('downloads an inherited skill through the effective set and an own one through the project', async () => {
		stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		expect(within(await row('wiki')).getByRole('link').getAttribute('href')).toBe(`/api/v1/projects/${PROJECT}/effective-skills/e1/bundle`);
		expect(within(await row('mine')).getByRole('link').getAttribute('href')).toBe(`/api/v1/projects/${PROJECT}/skills/p1/bundle`);
	});

	it('switches an inherited skill off, then back on', async () => {
		const reg = stub();
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		const box = within(await row('wiki')).getByRole('checkbox');
		await fireEvent.click(box);
		await waitFor(() => expect(reg.setUse).toHaveBeenCalledWith('e1', false));
		await waitFor(() => expect(within(screen.getByText('wiki', { selector: 'code' }).closest('li') as HTMLElement).getByText('Off in this project')).toBeTruthy());
		await fireEvent.click(within(await row('docs')).getByRole('checkbox'));
		await waitFor(() => expect(reg.setUse).toHaveBeenLastCalledWith('e2', true));
	});

	it('shows a refused switch in words and reloads what is stored', async () => {
		const reg = stub({ setUse: vi.fn(async () => { throw problem(403); }) });
		render(ProjectSkills, { projectID: PROJECT, canManage: true });
		await fireEvent.click(within(await row('wiki')).getByRole('checkbox'));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to change this project’s skills.');
		expect(reg.effective).toHaveBeenCalledTimes(2);
	});
});
