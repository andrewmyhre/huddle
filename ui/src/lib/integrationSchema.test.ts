import { describe, expect, it } from 'vitest';
import { draftsOf, emptyDraft, fieldErrorsFrom, fieldsOf, initialValues, keepConfig, levelSchema, rowsFromDrafts, SchemaFormError, toBody, validateRowsText } from './integrationSchema';

const schema = {
	type: 'object',
	required: ['workspace', 'bot_token', 'team_id'],
	properties: {
		workspace: { type: 'string', maxLength: 8 },
		tier: { type: 'integer', minimum: 1, maximum: 3 },
		ratio: { type: 'number' },
		region: { type: 'string', enum: ['eu', 'us'] },
		on: { type: 'boolean' },
		channels: { type: 'array', items: { type: 'object' } },
		team_id: { type: 'string', readOnly: true },
		bot_token: { type: 'string', writeOnly: true, title: 'Bot token' }
	}
};

describe('integration level schema to form (IMM-3025)', () => {
	it('classifies each property: secret, server-set, kind, required first', () => {
		const f = Object.fromEntries(fieldsOf(schema).map((x) => [x.name, x]));
		expect(f.bot_token).toMatchObject({ secret: true, serverSet: false, required: true, label: 'Bot token' });
		expect(f.team_id).toMatchObject({ secret: false, serverSet: true, required: false });
		expect(f.workspace).toMatchObject({ kind: 'text', maxLength: 8, required: true });
		expect(f.tier).toMatchObject({ kind: 'integer', minimum: 1, maximum: 3 });
		expect(f.ratio.kind).toBe('number');
		expect(f.region).toMatchObject({ kind: 'select', options: ['eu', 'us'] });
		expect(f.on.kind).toBe('boolean');
		expect(f.channels.kind).toBe('json');
		expect(fieldsOf(schema)[0].required).toBe(true);
		expect(fieldsOf(undefined)).toEqual([]);
		expect(fieldsOf({ type: 'object' })).toEqual([]);
	});

	it('never fills in a secret or a server-set value', () => {
		const v = initialValues(fieldsOf(schema), { workspace: 'acme', bot_token: 'LEAK', team_id: 'T1', on: true, channels: [{ name: 'a' }], tier: 2 });
		expect(v).toMatchObject({ workspace: 'acme', on: true, tier: '2' });
		expect(JSON.parse(v.channels as string)).toEqual([{ name: 'a' }]);
		expect('bot_token' in v).toBe(false);
		expect('team_id' in v).toBe(false);
		expect(JSON.stringify(v)).not.toContain('LEAK');
	});

	it('builds the body: typed values, a secret only when typed, nothing server-set, empty optionals left out', () => {
		const fields = fieldsOf(schema);
		const body = toBody(fields, { workspace: ' acme ', tier: '2', ratio: '1.5', region: 'eu', on: true, channels: '[{"name":"a"}]' }, { bot_token: 'tok' });
		expect(body).toEqual({ config: { workspace: 'acme', tier: 2, ratio: 1.5, region: 'eu', on: true, channels: [{ name: 'a' }] }, secrets: { bot_token: 'tok' } });
		const kept = toBody(fields, { workspace: 'acme', tier: '', region: '', on: false, channels: '' }, { bot_token: '' });
		expect(kept).toEqual({ config: { workspace: 'acme', on: false } });
		expect('secrets' in kept).toBe(false);
	});

	it('refuses a number or JSON that does not parse, naming the field', () => {
		const fields = fieldsOf(schema);
		expect(() => toBody(fields, { tier: '1.5' }, {})).toThrow(SchemaFormError);
		expect(() => toBody(fields, { tier: 'abc' }, {})).toThrow(/tier must be a whole number/);
		expect(() => toBody(fields, { ratio: 'x' }, {})).toThrow(/ratio must be a number/);
		expect(() => toBody(fields, { channels: '{' }, {})).toThrow(/channels is not valid JSON/);
	});

	it('keeps what the server does not own for a toggle', () => {
		expect(keepConfig(fieldsOf(schema), { workspace: 'acme', team_id: 'T1', bot_token: 'x', tier: 2, on: false })).toEqual({ workspace: 'acme', tier: 2, on: false });
	});

	it('finds one level of a kind', () => {
		expect(levelSchema([{ level: 'org', schema: { a: 1 } }], 'org')).toEqual({ a: 1 });
		expect(levelSchema([{ level: 'org', schema: {} }], 'project')).toBeUndefined();
		expect(levelSchema(null, 'org')).toBeUndefined();
	});
});

describe('row editor schema helpers (IMM-3147)', () => {
	const vol = {
		type: 'object',
		properties: {
			enabled: { type: 'boolean' },
			classes: {
				type: 'array',
				items: {
					type: 'object',
					required: ['name', 'largest'],
					properties: {
						smallest: { type: 'string', examples: ['1Gi'] },
						name: { type: 'string', 'x-options': 'storage-classes' },
						access_mode: { type: 'string', enum: ['ReadWriteMany', 'ReadWriteOnce'], default: 'ReadWriteMany' },
						largest: { type: 'string', examples: ['50Gi'] }
					}
				}
			},
			plain: { type: 'array', items: { type: 'string' } }
		}
	};
	const classes = () => fieldsOf(vol).find((f) => f.name === 'classes')!;

	it('an array of objects with plain properties is a row editor, required inputs first', () => {
		expect(classes().kind).toBe('rows');
		expect(classes().items!.map((i) => i.name)).toEqual(['name', 'largest', 'smallest', 'access_mode']);
		expect(classes().items!.find((i) => i.name === 'name')).toMatchObject({ optionSource: 'storage-classes', required: true });
		expect(classes().items!.find((i) => i.name === 'largest')!.examples).toEqual(['50Gi']);
		expect(fieldsOf(vol).find((f) => f.name === 'plain')!.kind).toBe('json');
	});

	it('a nested property keeps the whole field as JSON', () => {
		const s = { type: 'object', properties: { r: { type: 'array', items: { type: 'object', properties: { x: { type: 'array', items: { type: 'string' } } } } } } };
		expect(fieldsOf(s)[0].kind).toBe('json');
	});

	it('drafts round trip, drop empty optionals and name the row on a bad number', () => {
		const f = classes();
		const drafts = draftsOf(f.items!, [{ name: 'longhorn', largest: '50Gi', access_mode: 'ReadWriteOnce' }]);
		expect(rowsFromDrafts(f, drafts)).toEqual([{ name: 'longhorn', largest: '50Gi', access_mode: 'ReadWriteOnce' }]);
		expect(emptyDraft(f.items!)).toMatchObject({ name: '', access_mode: 'ReadWriteMany' });
		const num = fieldsOf({ type: 'object', properties: { r: { type: 'array', items: { type: 'object', properties: { n: { type: 'integer', title: 'Count' } } } } } })[0];
		expect(() => rowsFromDrafts(num, [{ n: '1' }, { n: 'x' }])).toThrow('r, row 2: Count must be a whole number.');
	});

	it('toBody sends the rows as an array', () => {
		const f = fieldsOf(vol);
		const values = { ...initialValues(f, {}), classes: JSON.stringify([{ name: 'a', largest: '1Gi' }]) };
		expect(toBody(f, values, {}).config.classes).toEqual([{ name: 'a', largest: '1Gi' }]);
	});

	it('validates JSON text live against the item schema', () => {
		const f = classes();
		expect(validateRowsText(f, '')).toBeNull();
		expect(validateRowsText(f, '[{"name":"a","largest":"1Gi"}]')).toBeNull();
		expect(validateRowsText(f, '[{')).toMatch(/not valid JSON/);
		expect(validateRowsText(f, '{}')).toMatch(/must be a list/);
		expect(validateRowsText(f, '[{"name":"a"}]')).toBe('classes, row 1: largest is required.');
		expect(validateRowsText(f, '[{"name":"a","largest":"1Gi","access_mode":"x"}]')).toMatch(/must be one of/);
	});

	it('maps the server validation text to fields', () => {
		const f = fieldsOf(vol);
		expect(fieldErrorsFrom('invalid config: /classes/1/name: minLength; /classes/0/largest: type', f).classes).toBe('Row 2: name cannot be empty. Row 1: largest has the wrong type.');
		expect(fieldErrorsFrom('/: required classes, enabled', f)).toMatchObject({ classes: 'This is required.', enabled: 'This is required.' });
		expect(fieldErrorsFrom('/nope: type', f)).toEqual({});
		expect(fieldErrorsFrom(null, f)).toEqual({});
	});
});
