import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import SchemaForm from './SchemaForm.svelte';
import { ApiError } from '$lib/api';
import { ADMIN_STORAGE_CLASSES_PATH, fetchStorageClasses, optionLoader, type OptionItem } from '$lib/api/integrations';

const schema = {
	type: 'object',
	required: ['classes', 'org_cap'],
	properties: {
		classes: {
			type: 'array',
			description: 'The storage classes a volume may use.',
			items: {
				type: 'object',
				required: ['name', 'largest'],
				properties: {
					name: { type: 'string', 'x-options': 'storage-classes' },
					access_mode: { type: 'string', enum: ['ReadWriteMany', 'ReadWriteOnce'], default: 'ReadWriteMany' },
					largest: { type: 'string', examples: ['50Gi'], description: 'The largest volume.' },
					smallest: { type: 'string', examples: ['1Gi'] }
				}
			}
		},
		org_cap: { type: 'string', examples: ['500Gi'], description: 'Total cap.' }
	}
};

const items: OptionItem[] = [
	{ value: 'longhorn', hint: 'driver.longhorn.io, reclaim delete', disabled: false, reason: '', isDefault: true },
	{ value: 'nfs', hint: 'nfs.csi.k8s.io', disabled: true, reason: 'the platform policy admits only longhorn', isDefault: false }
];

const mount = (over: Record<string, unknown> = {}) => {
	const onsave = vi.fn();
	const utils = render(SchemaForm, { props: { schema, idPrefix: 't', label: 'Volumes', onsave, ...over } });
	return { onsave, ...utils };
};

afterEach(cleanup);

describe('SchemaForm row editor and option picker (IMM-3147)', () => {
	it('adds, edits and removes rows and sends them as an array', async () => {
		const loader = vi.fn(async () => items);
		const { onsave } = mount({ optionLoader: loader, config: { classes: [{ name: 'longhorn', largest: '10Gi' }], org_cap: '1Ti' } });
		expect(screen.getByRole('group', { name: 'classes row 1' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Add row to classes' }));
		const row2 = screen.getByRole('group', { name: 'classes row 2' });
		// the schema default fills the access mode of a new row
		expect((within(row2).getByLabelText('access_mode') as HTMLSelectElement).value).toBe('ReadWriteMany');
		await waitFor(() => expect((within(row2).getByLabelText('name') as HTMLSelectElement).tagName).toBe('SELECT'));
		await fireEvent.change(within(row2).getByLabelText('name'), { target: { value: 'longhorn' } });
		await fireEvent.input(within(row2).getByLabelText('largest'), { target: { value: '5Gi' } });
		await fireEvent.change(within(row2).getByLabelText('access_mode'), { target: { value: 'ReadWriteOnce' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove classes row 1' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).toHaveBeenCalledWith({ config: { classes: [{ name: 'longhorn', largest: '5Gi', access_mode: 'ReadWriteOnce' }], org_cap: '1Ti' } });
		expect(loader).toHaveBeenCalledTimes(1); // one fetch shared by every row
	});

	it('shows examples as placeholders and descriptions under the fields', () => {
		mount({ config: { classes: [{ name: 'a', largest: '1Gi' }] } });
		expect(screen.getByLabelText('largest').getAttribute('placeholder')).toBe('50Gi');
		expect(screen.getByLabelText('org_cap').getAttribute('placeholder')).toBe('500Gi');
		expect(screen.getByText('The largest volume.')).toBeTruthy();
		expect(screen.getByText('Total cap.')).toBeTruthy();
	});

	it('the picker lists classes with hints and disables a class the platform does not admit', async () => {
		mount({ optionLoader: async () => items, config: { classes: [{ name: 'longhorn', largest: '1Gi' }] } });
		await waitFor(() => expect(screen.getByLabelText('name').tagName).toBe('SELECT'));
		const select = screen.getByLabelText('name') as HTMLSelectElement;
		const longhorn = within(select).getByRole('option', { name: /longhorn \(driver.longhorn.io, reclaim delete\) - cluster default/ }) as HTMLOptionElement;
		const nfs = within(select).getByRole('option', { name: /nfs.*unavailable: the platform policy admits only longhorn/ }) as HTMLOptionElement;
		expect(longhorn.disabled).toBe(false);
		expect(nfs.disabled).toBe(true);
	});

	it('degrades to a text input, with a note and Retry, when the option source fails', async () => {
		const loader = vi.fn().mockRejectedValueOnce(new ApiError(404, 'GET x', { title: 'Not Found', status: 404 } as never)).mockResolvedValue(items);
		const { onsave } = mount({ optionLoader: loader, config: { classes: [{ name: 'custom', largest: '1Gi' }], org_cap: '1Ti' } });
		await waitFor(() => expect((screen.getByLabelText('name') as HTMLElement).tagName).toBe('INPUT'));
		const input = screen.getByLabelText('name') as HTMLInputElement;
		expect(input.value).toBe('custom');
		expect(screen.getByText(/Could not load the list/)).toBeTruthy();
		await fireEvent.input(input, { target: { value: 'typed' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).toHaveBeenCalledWith({ config: { classes: [{ name: 'typed', largest: '1Gi' }], org_cap: '1Ti' } });
		await fireEvent.click(screen.getByRole('button', { name: /Retry/ }));
		await waitFor(() => expect((screen.getByLabelText('name') as HTMLElement).tagName).toBe('SELECT'));
		expect(loader).toHaveBeenCalledTimes(2);
	});

	it('is a plain text input when the form has no option loader at all', () => {
		mount({ config: { classes: [{ name: 'custom', largest: '1Gi' }] } });
		expect((screen.getByLabelText('name') as HTMLElement).tagName).toBe('INPUT');
		expect(screen.queryByText(/Could not load/)).toBeNull();
	});

	it('view as JSON is prefilled, validated live and round trips back to rows', async () => {
		const { onsave } = mount({ config: { classes: [{ name: 'a', largest: '1Gi' }], org_cap: '1Ti' } });
		await fireEvent.click(screen.getByRole('button', { name: 'View as JSON for classes' }));
		const box = screen.getByLabelText('classes (JSON)') as HTMLTextAreaElement;
		expect(JSON.parse(box.value)).toEqual([{ name: 'a', largest: '1Gi' }]);
		await fireEvent.input(box, { target: { value: '[{"name":"b"}]' } });
		expect((await screen.findByRole('alert')).textContent).toBe('classes, row 1: largest is required.');
		await fireEvent.click(screen.getByRole('button', { name: 'Back to rows for classes' }));
		expect(screen.getByText(/Fix the JSON before going back/)).toBeTruthy();
		await fireEvent.input(box, { target: { value: '[{"name":"b","largest":"2Gi"}]' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Back to rows for classes' }));
		expect((screen.getByLabelText('largest') as HTMLInputElement).value).toBe('2Gi');
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).toHaveBeenCalledWith({ config: { classes: [{ name: 'b', largest: '2Gi' }], org_cap: '1Ti' } });
	});

	it('does not save invalid JSON', async () => {
		const { onsave } = mount({ config: { classes: [], org_cap: '1Ti' } });
		await fireEvent.click(screen.getByRole('button', { name: 'View as JSON for classes' }));
		await fireEvent.input(screen.getByLabelText('classes (JSON)'), { target: { value: '[{' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).not.toHaveBeenCalled();
	});

	it('shows a server validation failure under the field it names', () => {
		mount({ config: { classes: [{ name: 'a', largest: '1Gi' }], org_cap: '1Ti' }, serverError: 'The request was refused: /classes/0/largest: minLength; /org_cap: type' });
		// described by the field, not announced a second time (the screen's banner already carries the full text)
		expect(screen.getByText('Row 1: largest cannot be empty.').id).toBe('t-classes-err');
		expect(screen.getByText('This has the wrong type.').id).toBe('t-org_cap-err');
	});
});

describe('storage class option source', () => {
	const body = { classes: [{ name: 'longhorn', provisioner: 'driver.longhorn.io', reclaim_policy: 'Delete', binding_mode: 'Immediate', default: true, admitted: true, reason: '' }, { name: 'nfs', provisioner: 'x', default: false, admitted: false, reason: 'not admitted' }] };
	const res = (status: number, b: unknown) => vi.fn(async (..._a: unknown[]) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } }));

	it('reads the contract shape: hints, default flag, disabled with the reason', async () => {
		const f = res(200, body);
		const got = await fetchStorageClasses(ADMIN_STORAGE_CLASSES_PATH, f as never);
		expect(f.mock.calls[0][0]).toBe('/api/v1/admin/integrations/volumes/storage-classes');
		expect(got).toEqual([
			{ value: 'longhorn', hint: 'driver.longhorn.io, reclaim delete', disabled: false, reason: '', isDefault: true },
			{ value: 'nfs', hint: 'x', disabled: true, reason: 'not admitted', isDefault: false }
		]);
	});

	it('reads the older project answer (no admitted field) as admitted', async () => {
		const got = await fetchStorageClasses('/p', res(200, { classes: [{ name: 'longhorn', provisioner: 'p', default: true, largest: '1Gi', smallest: '1Gi' }] }) as never);
		expect(got[0]).toMatchObject({ value: 'longhorn', disabled: false });
	});

	it('picks the admin route or the project route, and rejects when the server answers 404', async () => {
		const f = res(200, body);
		await optionLoader({ projectID: 'a b' }, f as never)('storage-classes');
		expect(f.mock.calls[0][0]).toBe('/api/v1/projects/a%20b/integrations/volumes/classes');
		await expect(fetchStorageClasses('/x', res(404, { title: 'Not Found', status: 404 }) as never)).rejects.toMatchObject({ status: 404 });
		await expect(optionLoader({})('other')).rejects.toThrow();
	});
});

describe('SchemaForm nested objects (IMM-3151)', () => {
	const builtinSchema = {
		type: 'object',
		properties: {
			builtin: {
				type: 'object',
				description: 'Built-in volumes.',
				properties: {
					sessions: {
						type: 'object',
						properties: {
							class: { type: 'string', 'x-options': 'storage-classes' },
							access_mode: { type: 'string', enum: ['ReadWriteMany', 'ReadWriteOnce'] },
							size: { type: 'string', examples: ['1Gi'] }
						}
					},
					repos: {
						type: 'object',
						properties: { class: { type: 'string', 'x-options': 'storage-classes' }, size: { type: 'string', examples: ['10Gi'] } }
					},
					max_size: { type: 'string', examples: ['1Ti'] }
				}
			},
			odd: { type: 'object', properties: { secret: { type: 'string', writeOnly: true } } }
		}
	};
	const mountB = (over: Record<string, unknown> = {}) => {
		const onsave = vi.fn();
		render(SchemaForm, { props: { schema: builtinSchema, idPrefix: 'b', label: 'Volumes', onsave, ...over } });
		return onsave;
	};

	it('draws fieldsets of typed inputs, prefilled, with placeholders and pickers', async () => {
		mountB({ optionLoader: vi.fn(async () => items), config: { builtin: { sessions: { class: 'longhorn', size: '2Gi' } } } });
		const sessions = screen.getByRole('group', { name: 'sessions' });
		const repos = screen.getByRole('group', { name: 'repos' });
		await waitFor(() => expect((within(sessions).getByLabelText('class') as HTMLSelectElement).tagName).toBe('SELECT'));
		expect((within(sessions).getByLabelText('size') as HTMLInputElement).value).toBe('2Gi');
		expect((within(repos).getByLabelText('size') as HTMLInputElement).placeholder).toBe('10Gi');
		expect((within(sessions).getByLabelText('access_mode') as HTMLSelectElement).tagName).toBe('SELECT');
		// a nested object holding a secret keeps the JSON box
		expect(screen.getByLabelText('odd (JSON)')).toBeTruthy();
	});

	it('sends only what is set, nested, and omits empty optional values and empty objects', async () => {
		const onsave = mountB();
		await fireEvent.input(within(screen.getByRole('group', { name: 'repos' })).getByLabelText('size'), { target: { value: '20Gi' } });
		await fireEvent.change(within(screen.getByRole('group', { name: 'sessions' })).getByLabelText('access_mode'), { target: { value: 'ReadWriteOnce' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).toHaveBeenCalledWith({ config: { builtin: { sessions: { access_mode: 'ReadWriteOnce' }, repos: { size: '20Gi' } } } });
	});

	it('sends no builtin at all when nothing is set', async () => {
		const onsave = mountB();
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(onsave).toHaveBeenCalledWith({ config: {} });
	});

	it('shows a server error under the nested input it names', async () => {
		mountB({ serverError: 'validation failed: /builtin/sessions/size: pattern; /builtin/repos/class: minLength' });
		expect(within(screen.getByRole('group', { name: 'sessions' })).getByText('This is not in the expected format.')).toBeTruthy();
		expect(within(screen.getByRole('group', { name: 'repos' })).getByText('This cannot be empty.')).toBeTruthy();
	});
});
