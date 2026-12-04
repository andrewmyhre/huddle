import { describe, expect, it } from 'vitest';
import { fieldsOf, initialValues, keepConfig, levelSchema, SchemaFormError, toBody } from './integrationSchema';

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
