import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import StepCard from './StepCard.svelte';
import panelSource from './StepSettings.svelte?raw';
import cardSource from './StepCard.svelte?raw';
import { NO_SETTINGS, type StepNode, type StepSettings } from './flow';
import { STEP_OPTIONS, type StepOptions } from './settings';

// IMM-3243: a prompt step's Settings panel on its card: skill, profile and pod limits, and the card's summary.

const plan: StepNode = { id: 's1', title: 'Plan', prompt: 'do it', outcomes: [] };

function setup(step: StepNode = plan, opts: Partial<StepOptions> = {}) {
	const onchange = vi.fn();
	const load = vi.fn();
	const options: StepOptions = {
		skills: () => ({ names: ['review', 'triage'], complete: true, status: 'ready' }),
		profiles: () => ({ names: ['coder', 'reviewer'], complete: true, status: 'ready' }),
		ceiling: () => null,
		load,
		...opts
	};
	const r = render(StepCard, { props: { step, onchange, ondelete: vi.fn() }, context: new Map([[STEP_OPTIONS, options]]) });
	return { onchange, load, ...r };
}

async function open(title = 'Plan') {
	await fireEvent.click(screen.getByRole('button', { name: `More actions for ${title}` }));
	await fireEvent.click(screen.getByRole('menuitem', { name: 'Settings' }));
	return screen.getByRole('group', { name: `Settings of ${title}` });
}
const pick = (panel: HTMLElement, label: 'Skill' | 'Profile', value: string) => fireEvent.change(within(panel).getByLabelText(label), { target: { value } });
async function type(panel: HTMLElement, label: string, value: string) {
	const input = within(panel).getByLabelText(label);
	await fireEvent.input(input, { target: { value } });
	await fireEvent.change(input);
}
const changed = (onchange: ReturnType<typeof vi.fn>): StepSettings => onchange.mock.calls.at(-1)![0].settings;

describe('StepSettings (IMM-3243)', () => {
	afterEach(cleanup);

	it('opens from a prompt step’s menu, loads the names, and focuses the skill', async () => {
		const { load } = setup();
		const panel = await open();
		expect(load).toHaveBeenCalled();
		expect(document.activeElement).toBe(within(panel).getByLabelText('Skill'));
		const skill = within(panel).getByLabelText('Skill') as HTMLSelectElement;
		expect([...skill.options].map((o) => o.textContent)).toEqual(['None', 'review', 'triage', 'Other…']);
	});

	it('is not on an approval gate’s menu', async () => {
		setup({ ...plan, kind: 'approval', outcomes: [{ id: 'o1', label: 'Approve', fields: [], saved: true }] });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		expect(screen.queryByRole('menuitem', { name: 'Settings' })).toBeNull();
	});

	it('sets and clears the skill, and sets the profile', async () => {
		const { onchange, rerender } = setup();
		const panel = await open();
		await pick(panel, 'Skill', 'review');
		expect(changed(onchange)).toEqual({ ...NO_SETTINGS, skill: 'review' });
		await rerender({ step: { ...plan, settings: { ...NO_SETTINGS, skill: 'review' } } });
		await pick(panel, 'Skill', '');
		expect(changed(onchange)).toEqual({ ...NO_SETTINGS });
		await pick(panel, 'Profile', 'coder');
		expect(changed(onchange)).toMatchObject({ profile: 'coder' });
	});

	it('takes a name not in the list through Other', async () => {
		const { onchange } = setup();
		const panel = await open();
		await pick(panel, 'Skill', '__other__');
		const typed = within(panel).getByRole('textbox', { name: 'Skill name' });
		await fireEvent.input(typed, { target: { value: 'my-skill' } });
		await fireEvent.change(typed);
		expect(changed(onchange)).toMatchObject({ skill: 'my-skill' });
	});

	it('warns when both a skill and a profile are set, as the run fails', async () => {
		setup({ ...plan, settings: { ...NO_SETTINGS, skill: 'review' } });
		const panel = await open();
		expect(within(panel).queryByTestId('settings-both')).toBeNull();
		await pick(panel, 'Profile', 'coder');
		expect(within(panel).getByTestId('settings-both').textContent).toMatch(/both a profile and a skill fails when it runs/);
		await pick(panel, 'Skill', '');
		expect(within(panel).queryByTestId('settings-both')).toBeNull();
	});

	it('sets and clears pod limits, saving a valid value and refusing one over the limits', async () => {
		const { onchange, rerender } = setup();
		const panel = await open();
		await type(panel, 'CPU limit', ' 2 ');
		expect(changed(onchange)).toEqual({ ...NO_SETTINGS, cpu_limit: '2' });
		await rerender({ step: { ...plan, settings: { ...NO_SETTINGS, cpu_limit: '2' } } });
		onchange.mockClear();
		await type(panel, 'Memory limit', '9Gi');
		expect(within(panel).getByTestId('settings-error').textContent).toBe('Not saved: Memory limit “9Gi” is over the most allowed, 8Gi.');
		expect(onchange).not.toHaveBeenCalled();
		// Done keeps the panel open while a value would be refused.
		await fireEvent.click(within(panel).getByRole('button', { name: 'Done' }));
		expect(screen.getByTestId('step-settings')).toBeTruthy();
		await type(panel, 'Memory limit', '1Gi');
		await type(panel, 'Memory request', '2Gi');
		expect(within(panel).getByTestId('settings-error').textContent).toMatch(/over the memory limit/);
		await type(panel, 'Memory request', '');
		expect(changed(onchange)).toEqual({ ...NO_SETTINGS, cpu_limit: '2', memory_limit: '1Gi' });
		await type(panel, 'CPU limit', '');
		expect(changed(onchange)).toMatchObject({ cpu_limit: '' });
	});

	it('holds a limit to the install’s bounds when the ceiling is known, and says them', async () => {
		const { onchange } = setup(plan, { ceiling: () => ({ memory_limit: '', memory_request: '', cpu_limit: '3' }) });
		const panel = await open();
		expect(within(panel).getByText(/Most a step may ask for here: memory limit 2Gi, memory request 512Mi, 3 CPU/)).toBeTruthy();
		await type(panel, 'CPU limit', '4');
		expect(within(panel).getByTestId('settings-error').textContent).toMatch(/on this install, 3/);
		expect(onchange).not.toHaveBeenCalled();
	});

	it('says the install’s limits apply, with the defaults, when the ceiling is not known', async () => {
		setup();
		const panel = await open();
		expect(within(panel).getByText(/install’s limits apply: by default at most a 2Gi memory limit, a 512Mi memory request and 2 CPU/)).toBeTruthy();
		expect(within(panel).queryByText(/8Gi/)).toBeNull();
	});

	it('links the limits to the rules note, and every field to a problem or the both-names warning', async () => {
		setup({ ...plan, settings: { ...NO_SETTINGS, skill: 'review' } });
		const panel = await open();
		const note = within(panel).getByText(/Empty inherits from the profile/);
		const cpu = within(panel).getByLabelText('CPU limit');
		expect(cpu.getAttribute('aria-describedby')).toBe(note.id);
		expect(within(panel).getByLabelText('Skill').hasAttribute('aria-describedby')).toBe(false);
		await pick(panel, 'Profile', 'coder');
		expect(within(panel).getByLabelText('Skill').getAttribute('aria-describedby')).toBe(within(panel).getByTestId('settings-both').id);
		await type(panel, 'CPU limit', '9');
		const err = within(panel).getByTestId('settings-error').id;
		expect(cpu.getAttribute('aria-describedby')).toBe(`${note.id} ${err}`);
		expect(within(panel).getByLabelText('Profile').getAttribute('aria-describedby')).toContain(err);
	});

	it('follows the step’s settings when they change outside (undo)', async () => {
		const { rerender } = setup({ ...plan, settings: { ...NO_SETTINGS, cpu_limit: '2' } });
		const panel = await open();
		expect((within(panel).getByLabelText('CPU limit') as HTMLInputElement).value).toBe('2');
		await rerender({ step: { ...plan, settings: { ...NO_SETTINGS, cpu_limit: '1' } } });
		expect((within(panel).getByLabelText('CPU limit') as HTMLInputElement).value).toBe('1');
	});

	it('closes on Done and on Esc, and writes nothing untouched', async () => {
		const { onchange } = setup({ ...plan, settings: { ...NO_SETTINGS, skill: 'review' } });
		let panel = await open();
		await fireEvent.click(within(panel).getByRole('button', { name: 'Done' }));
		expect(screen.queryByTestId('step-settings')).toBeNull();
		panel = await open();
		await fireEvent.keyDown(within(panel).getByLabelText('CPU limit'), { key: 'Escape' });
		expect(screen.queryByTestId('step-settings')).toBeNull();
		expect(onchange).not.toHaveBeenCalled();
	});

	it('gives focus back to the opener after Done and after Esc', async () => {
		setup({ ...plan, settings: { ...NO_SETTINGS, skill: 'review' } });
		const summary = screen.getByTestId('settings-summary');
		await fireEvent.click(summary);
		await fireEvent.click(within(screen.getByTestId('step-settings')).getByRole('button', { name: 'Done' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId('settings-summary')));
		cleanup();
		setup();
		const panel = await open();
		await fireEvent.keyDown(within(panel).getByLabelText('CPU limit'), { key: 'Escape' });
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'More actions for Plan' })));
	});

	it('sums up the settings on the card, and the summary opens them', async () => {
		setup({ ...plan, settings: { ...NO_SETTINGS, skill: 'review', cpu_limit: '2' } });
		const summary = screen.getByTestId('settings-summary');
		expect(summary.textContent).toBe('skill: review · 2 CPU');
		await fireEvent.click(summary);
		expect(screen.getByRole('group', { name: 'Settings of Plan' })).toBeTruthy();
		cleanup();
		setup();
		expect(screen.queryByTestId('settings-summary')).toBeNull();
		cleanup();
		render(StepCard, { props: { step: { ...plan, settings: { ...NO_SETTINGS, profile: 'coder' } }, onchange: vi.fn(), ondelete: vi.fn(), readonly: true } });
		expect(screen.getByTestId('settings-summary').tagName).toBe('P');
	});

	it('works without the options context: the pickers offer None and Other', async () => {
		render(StepCard, { props: { step: plan, onchange: vi.fn(), ondelete: vi.fn() } });
		const panel = await open();
		expect([...(within(panel).getByLabelText('Skill') as HTMLSelectElement).options].map((o) => o.textContent)).toEqual(['None', 'Other…']);
	});

	// Layout is not computed in happy-dom, so the rules are read from the source, as the other card tests do.
	it('gives the panel’s controls, the summary and the menu items a 44px floor on a touch screen', () => {
		expect(panelSource).toMatch(/@media \(pointer: coarse\) \{\s*\.done \{\s*min-height: var\(--touch, 44px\);/);
		expect(panelSource).toMatch(/\.field :global\(select\),\s*\.field input \{\s*min-height: var\(--touch, 44px\);/);
		expect(cardSource).toMatch(/@media \(pointer: coarse\) \{\s*\.settings-summary \{\s*min-height: var\(--touch, 44px\);\s*\}\s*\.menu-item \{\s*min-height: var\(--touch, 44px\);/);
		// The limits wrap to one column on a narrow card.
		expect(panelSource).toMatch(/grid-template-columns: repeat\(auto-fit, minmax\(6rem, 1fr\)\);/);
	});
});
