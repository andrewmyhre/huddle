import { describe, it, expect, afterEach } from 'vitest';
import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import StepOutputs from './StepOutputs.svelte';
import { newFieldRow, newSubRow, toFields, type FieldRow } from '$lib/api/outputFields';

// IMM-3274: the classic editor's Outputs: Text, Number, Yes or no and Object, each with a List box.

describe('StepOutputs', () => {
	afterEach(cleanup);

	it('offers the four base types and a List box on each output', async () => {
		const row = newFieldRow();
		row.label = 'Scores';
		const rows: FieldRow[] = [row];
		render(StepOutputs, { rows, idPrefix: 't' });
		const type = screen.getByRole('combobox', { name: 'Output 1 type' }) as HTMLSelectElement;
		expect([...type.options].map((o) => o.value)).toEqual(['text', 'number', 'yes_no', 'object']);
		await fireEvent.change(type, { target: { value: 'number' } });
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Output 1 is a list' }));
		expect(toFields(rows)).toEqual([{ name: 'scores', label: 'Scores', type: 'number', list: true, description: '' }]);
	});

	it('shows the fields of an object, each of which may be a list', async () => {
		const row = newFieldRow();
		row.label = 'Owner';
		row.type = 'object';
		row.fields = [newSubRow()];
		const rows: FieldRow[] = [row];
		render(StepOutputs, { rows, idPrefix: 't' });
		const sub = screen.getByRole('textbox', { name: 'Output 1 item field 1 label' });
		await fireEvent.input(sub, { target: { value: 'Roles' } });
		expect([...(screen.getByRole('combobox', { name: 'Output 1 item field 1 type' }) as HTMLSelectElement).options].map((o) => o.value)).toEqual(['text', 'number', 'yes_no']);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Output 1 item field 1 is a list' }));
		expect(toFields(rows)).toEqual([{ name: 'owner', label: 'Owner', type: 'object', description: '', fields: [{ name: 'roles', label: 'Roles', type: 'text', list: true, description: '' }] }]);
	});
});
