import { describe, expect, it } from 'vitest';
import { nameFromLabel, newFieldRow, outputsProblem, previewNames, toFields, toRows } from './outputFields';

describe('output field names', () => {
	it('are made from the label', () => {
		expect(nameFromLabel('Issue ids')).toBe('issue_ids');
		expect(nameFromLabel('  PR URL!  ')).toBe('pr_url');
		expect(nameFromLabel('3 things')).toBe('f_3_things');
		expect(nameFromLabel('???')).toBe('field');
		expect(nameFromLabel('x'.repeat(60)).length).toBe(40);
	});
	it('are unique among the rows and never change for a saved row', () => {
		const rows = toRows([{ name: 'issue_ids', label: 'Old label', type: 'text_list', description: '' }]);
		rows[0].label = 'Something else';
		const a = newFieldRow();
		a.label = 'Issue ids';
		const b = newFieldRow();
		b.label = 'Issue ids';
		expect(toFields([...rows, a, b]).map((f) => f.name)).toEqual(['issue_ids', 'issue_ids_2', 'issue_ids_3']);
	});
	it('keep the answer a saved field belongs to (IMM-3195)', () => {
		const id = '00000000-0000-4000-8000-000000000001';
		const rows = toRows([
			{ name: 'reason', label: 'Reason', type: 'text', description: '', answer_id: id },
			{ name: 'summary', label: 'Summary', type: 'text', description: '' }
		]);
		expect(toFields(rows).map((f) => f.answer_id)).toEqual([id, undefined]);
	});
	it('leave out a row with no label, and ask for the fields of a list of objects', () => {
		const blank = newFieldRow();
		const list = newFieldRow();
		list.label = 'Leaves';
		list.type = 'object_list';
		expect(toFields([blank, list]).map((f) => f.name)).toEqual(['leaves']);
		expect(outputsProblem([blank, list])).toContain('Leaves');
		expect(outputsProblem([blank])).toBeNull();
	});
	it('never silently delete a saved row whose label was cleared, and preview the names it saves', () => {
		const rows = toRows([{ name: 'leaves', label: 'Leaves', type: 'object_list', description: '', fields: [{ name: 'id', label: 'Id', type: 'text', description: '' }] }]);
		rows[0].fields[0].label = '';
		expect(outputsProblem(rows)).toContain('id');
		rows[0].fields[0].label = 'Id';
		rows[0].label = ' ';
		expect(outputsProblem(rows)).toContain('leaves');
		const blank = newFieldRow();
		const fresh = newFieldRow();
		fresh.label = 'Leaves';
		expect(previewNames([blank, fresh])).toEqual(['', 'leaves']);
		expect(previewNames([blank, fresh])[1]).toBe(toFields([blank, fresh])[0].name);
	});
});
