// The output schema's patterns (IMM-2195): the SDK is given the schema
// without them (relaxPatterns), and the reply is checked against the whole
// schema afterwards with RE2 (patternCheck).

import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { describe, expect, it } from 'vitest';
import type { JsonObject } from '@bufbuild/protobuf';
import { RE2JS } from 're2js';
import { hasPatterns, PATTERN_MISMATCH_REASON, patternCheck, relaxPatterns } from './patterns.js';

const require = createRequire(import.meta.url);
const { Ajv2020 } = require('ajv/dist/2020') as { Ajv2020: new (o: object) => { compile: (s: unknown) => (v: unknown) => boolean } };

/** Ajv as the CLI runs it: JavaScript's own RegExp. Only for small values. */
const jsValid = (schema: unknown, value: unknown): boolean => new Ajv2020({ strict: false }).compile(schema)(value);

const strSchema = (pattern: string): JsonObject => ({ type: 'object', properties: { s: { type: 'string', pattern } } });

/** The corpus server/schemaregex_test.go checks Huddle's submit check with. */
const corpus = JSON.parse(readFileSync(new URL('../../../server/testdata/portable-patterns.json', import.meta.url), 'utf8')) as {
  portable: Array<{ pattern: string; match: string[]; nomatch: string[] }>;
  refused: Array<{ pattern: string; why: string }>;
};

describe('patternCheck agrees with JavaScript on what Huddle accepts', () => {
  it('has a corpus to check', () => {
    expect(corpus.portable.length).toBeGreaterThan(20);
  });
  for (const p of corpus.portable) {
    it(`matches ${JSON.stringify(p.pattern)} as JavaScript's RegExp with u does`, () => {
      // Both engines compile it: what Go accepts at submit, re2js must too.
      expect(() => RE2JS.compile(p.pattern)).not.toThrow();
      const { check, problem } = patternCheck(strSchema(p.pattern));
      expect(problem).toBeUndefined();
      const js = new RegExp(p.pattern, 'u');
      for (const s of p.match) {
        expect(js.test(s), `JavaScript on ${JSON.stringify(s)}`).toBe(true);
        expect(check!({ s }), `RE2 on ${JSON.stringify(s)}`).toBeUndefined();
      }
      for (const s of p.nomatch) {
        expect(js.test(s), `JavaScript on ${JSON.stringify(s)}`).toBe(false);
        expect(check!({ s }), `RE2 on ${JSON.stringify(s)}`).toMatch(PATTERN_MISMATCH_REASON);
      }
    });
  }
  // Why Huddle refuses these: the two engines answer differently.
  it.each([
    ['\\s', ' '],
    ['\\s', '\u000b'],
    ['[\\S]', ' '],
    ['^.$', '\r'],
    ['^.$', ' '],
    ['^[]a]$', ']a'],
  ])('%s on %j: RE2 and JavaScript disagree, so Huddle refuses it', (pattern, s) => {
    let js: boolean | 'error';
    try {
      js = new RegExp(pattern, 'u').test(s);
    } catch {
      js = 'error';
    }
    const { check } = patternCheck(strSchema(pattern));
    const re2 = check!({ s }) === undefined;
    expect(re2).not.toBe(js);
    expect(corpus.refused.map((r) => r.pattern)).toContain(pattern);
  });
});

describe('patternCheck is fast where JavaScript is not', () => {
  // The cases measured under Bun's JavaScriptCore: 37 s, 7.1 s and 0.6 s
  // each (IMM-2195). RE2 answers them at once.
  // Each has a long string it refuses and one it accepts.
  it.each([
    ['^\\d*\\d*\\d*\\d*x$', '1'.repeat(800), '1'.repeat(800) + 'x'],
    ['[a-z]+x', 'a'.repeat(80_000), 'a'.repeat(80_000) + 'x'],
    ['[a-z]+[0-9]', 'a'.repeat(262_144), 'a'.repeat(262_144) + '1'],
    ['(aa?)+$', 'a'.repeat(40) + '!', 'a'.repeat(40)],
    ['^(a+)+$', 'a'.repeat(40) + '!', 'a'.repeat(40)],
  ])('%s on a long string', (pattern, refused, accepted) => {
    const schema = strSchema(pattern);
    const { check } = patternCheck(schema);
    const start = performance.now();
    expect(check!({ s: refused })).toMatch(PATTERN_MISMATCH_REASON);
    expect(check!({ s: accepted })).toBeUndefined();
    expect(performance.now() - start).toBeLessThan(1000);
    expect(JSON.stringify(relaxPatterns(schema))).not.toContain('pattern');
  });
  it('checks every element of a long array', () => {
    const schema: JsonObject = { type: 'object', properties: { a: { type: 'array', items: { type: 'string', pattern: '^(a+)+$' } } } };
    const a = Array.from({ length: 64 }, () => 'a'.repeat(40));
    const { check } = patternCheck(schema);
    const start = performance.now();
    expect(check!({ a })).toBeUndefined();
    expect(check!({ a: [...a, 'a'.repeat(40) + '!'] })).toMatch('at /a/64');
    expect(performance.now() - start).toBeLessThan(1000);
  });
});

describe('patternCheck', () => {
  it('needs no check for a schema without patterns', () => {
    expect(patternCheck({ type: 'object', properties: { pattern: { type: 'string' } } })).toEqual({});
  });
  it('checks patternProperties keys and propertyNames patterns', () => {
    const schema: JsonObject = {
      type: 'object',
      properties: { m: { type: 'object', patternProperties: { '^n_': { type: 'integer' } }, propertyNames: { pattern: '^[a-z_]+$' } } },
    };
    const { check } = patternCheck(schema);
    expect(check!({ m: { n_a: 1, b: 'x' } })).toBeUndefined();
    expect(check!({ m: { n_a: 'x' } })).toMatch('at /m/n_a: must be integer');
    expect(check!({ m: { B: 1 } })).toMatch('must match pattern "^[a-z_]+$"');
  });
  it('follows the schema exactly, anyOf and not included', () => {
    const schema: JsonObject = {
      type: 'object',
      properties: {
        id: { anyOf: [{ type: 'null' }, { type: 'string', pattern: '^[0-9]+$' }] },
        tag: { not: { pattern: '^x' } },
      },
    };
    const { check } = patternCheck(schema);
    expect(check!({ id: null, tag: 'a' })).toBeUndefined();
    expect(check!({ id: '12', tag: 'a' })).toBeUndefined();
    expect(check!({ id: '1a' })).toMatch(PATTERN_MISMATCH_REASON);
    expect(check!({ tag: 'xa' })).toMatch('at /tag: must NOT be valid');
  });
  it('picks the draft $schema names', () => {
    // Draft 4's exclusiveMaximum is a flag; 2020-12's is a number.
    const d4: JsonObject = { $schema: 'http://json-schema.org/draft-04/schema#', type: 'object', properties: { n: { maximum: 3, exclusiveMaximum: true }, s: { pattern: '^a' } } };
    expect(patternCheck(d4).check!({ n: 3, s: 'a' })).toMatch('at /n');
    expect(patternCheck(d4).check!({ n: 2, s: 'a' })).toBeUndefined();
    for (const id of ['http://json-schema.org/draft-06/schema#', 'http://json-schema.org/draft-07/schema#', 'https://json-schema.org/draft/2019-09/schema']) {
      const { check, problem } = patternCheck({ $schema: id, type: 'object', properties: { s: { pattern: '^a' } } });
      expect(problem, id).toBeUndefined();
      expect(check!({ s: 'b' }), id).toMatch(PATTERN_MISMATCH_REASON);
    }
  });
  it('gives a problem, not a check, for a $schema it does not know', () => {
    expect(patternCheck({ $schema: 'https://example.com/s', pattern: 'a' }).problem).toMatch('does not know $schema');
    const long = patternCheck({ $schema: 'https://example.com/' + 'x'.repeat(2000), pattern: 'a' }).problem!;
    expect(long).toMatch('does not know $schema');
    expect(long.length).toBe(500);
  });
  it('bounds its reason', () => {
    const key = 'k'.repeat(1000);
    const { check } = patternCheck({ type: 'object', properties: { [key]: { pattern: '^a' } } });
    expect(check!({ [key]: 'b' })!.length).toBeLessThanOrEqual(500);
  });
});

describe('relaxPatterns', () => {
  // What an emptied schema becomes: always valid, but not skipped by Ajv.
  const F = { not: false };
  it('returns a schema without patterns as it is', () => {
    const s: JsonObject = { type: 'object', not: { type: 'null' }, oneOf: [{ type: 'object' }] };
    expect(relaxPatterns(s)).toBe(s);
  });
  it('does not modify its input', () => {
    const s: JsonObject = { type: 'object', properties: { a: { pattern: '^a' } }, oneOf: [{ pattern: 'b' }] };
    const before = JSON.stringify(s);
    relaxPatterns(s);
    expect(JSON.stringify(s)).toBe(before);
  });
  it('removes pattern wherever a schema is, and leaves data alone', () => {
    const s: JsonObject = {
      type: 'object',
      properties: { a: { type: 'string', pattern: '^a' }, pattern: { type: 'string' } },
      items: [{ pattern: 'x' }],
      prefixItems: [{ pattern: 'x' }],
      allOf: [{ pattern: 'x' }],
      anyOf: [{ pattern: 'x' }],
      $defs: { d: { pattern: 'x' } },
      definitions: { d: { pattern: 'x' } },
      dependentSchemas: { a: { pattern: 'x' } },
      additionalProperties: { pattern: 'x' },
      propertyNames: { pattern: 'x' },
      contains: { pattern: 'x' },
      'x-vendor': { pattern: 'x' },
      enum: [{ pattern: 'kept' }],
      const: { pattern: 'kept' },
      default: { pattern: 'kept' },
      examples: [{ pattern: 'kept' }],
    };
    const r = relaxPatterns(s);
    expect(hasPatterns({ ...r, enum: [], const: null, default: null, examples: [] })).toBe(false);
    expect(r.enum).toEqual([{ pattern: 'kept' }]);
    expect(r.const).toEqual({ pattern: 'kept' });
    expect(r.default).toEqual({ pattern: 'kept' });
    expect(r.examples).toEqual([{ pattern: 'kept' }]);
    expect((r.properties as JsonObject).pattern).toEqual({ type: 'string' });
    expect((r.properties as JsonObject).a).toEqual({ type: 'string' });
  });
  it('reads properties as names, so a property called enum or not is still a schema', () => {
    const r = relaxPatterns({
      type: 'object',
      properties: { enum: { type: 'string', pattern: '^a' }, not: { pattern: 'b' }, if: { pattern: 'c' } },
      $defs: { const: { pattern: 'd' } },
    });
    expect(r).toEqual({ type: 'object', properties: { enum: { type: 'string' }, not: F, if: F }, $defs: { const: F } });
  });
  it('removes patternProperties with its additionalProperties and every unevaluatedProperties', () => {
    const s: JsonObject = {
      type: 'object',
      properties: { k: { type: 'object', patternProperties: { '^n': { type: 'integer' } }, additionalProperties: false } },
      unevaluatedProperties: false,
      allOf: [{ unevaluatedProperties: false }],
    };
    const r = relaxPatterns(s);
    expect(r).toEqual({ type: 'object', properties: { k: { type: 'object' } }, allOf: [F] });
    // Kept without patternProperties: a pattern alone does not make names unevaluated.
    expect(relaxPatterns({ type: 'object', unevaluatedProperties: false, properties: { a: { pattern: 'x' } } })).toEqual({
      type: 'object',
      unevaluatedProperties: false,
      properties: { a: F },
    });
  });
  it('removes a not over a pattern or a reference, and keeps one over neither', () => {
    expect(relaxPatterns({ type: 'object', not: { pattern: 'x' } })).toEqual({ type: 'object' });
    expect(relaxPatterns({ type: 'object', not: { $ref: '#/$defs/d' }, $defs: { d: { pattern: 'x' } } })).toEqual({ type: 'object', $defs: { d: F } });
    expect(relaxPatterns({ type: 'object', not: { type: 'null' }, properties: { a: { pattern: 'x' } } })).toEqual({
      type: 'object',
      not: { type: 'null' },
      properties: { a: F },
    });
  });
  it('turns a oneOf over a pattern into anyOf, beside an existing anyOf', () => {
    expect(relaxPatterns({ type: 'object', oneOf: [{ pattern: 'a' }, { pattern: 'b' }] })).toEqual({ type: 'object', anyOf: [F, F] });
    expect(relaxPatterns({ type: 'object', anyOf: [{ type: 'string' }], oneOf: [{ pattern: 'a' }] })).toEqual({
      type: 'object',
      anyOf: [{ type: 'string' }],
      allOf: [{ anyOf: [F] }],
    });
    const kept = relaxPatterns({ type: 'object', oneOf: [{ type: 'string' }], properties: { a: { pattern: 'x' } } });
    expect(kept.oneOf).toEqual([{ type: 'string' }]);
  });
  it('turns an if over a pattern into anyOf of (if and then) and else', () => {
    expect(relaxPatterns({ type: 'object', if: { pattern: 'a' }, then: { pattern: 'b' }, else: { minLength: 2 } })).toEqual({
      type: 'object',
      allOf: [{ anyOf: [{ allOf: [F, F] }, { minLength: 2 }] }],
    });
    expect(relaxPatterns({ type: 'object', if: { type: 'string' }, then: { pattern: 'b' }, else: { pattern: 'c' } })).toEqual({
      type: 'object',
      if: { type: 'string' },
      then: F,
      else: F,
    });
    expect(relaxPatterns({ type: 'object', then: { pattern: 'b' } })).toEqual({ type: 'object', then: F });
  });
  it('adds not: false only where it removed something', () => {
    expect(relaxPatterns({ type: 'object', properties: { a: { pattern: 'x' }, b: { description: 'd' }, c: {} } }).properties).toEqual({
      a: F,
      b: { description: 'd' },
      c: {},
    });
  });
  it('removes maxContains when contains has a pattern', () => {
    expect(relaxPatterns({ type: 'array', contains: { pattern: 'a' }, minContains: 1, maxContains: 2 })).toEqual({ type: 'array', contains: F, minContains: 1 });
    expect(relaxPatterns({ type: 'array', contains: { type: 'string' }, maxContains: 2, items: { pattern: 'a' } })).toEqual({
      type: 'array',
      contains: { type: 'string' },
      maxContains: 2,
      items: F,
    });
  });

  // Every value the whole schema accepts, the relaxed one accepts too, so
  // the SDK never refuses a reply patternCheck would pass; and the whole
  // schema, by patternCheck, still refuses what it refused.
  const cases: Array<{ name: string; schema: JsonObject; values: unknown[] }> = [
    { name: 'not', schema: { type: 'object', properties: { s: { not: { pattern: '^x' } } } }, values: [{ s: 'a' }, { s: 'xa' }, { s: 1 }] },
    {
      name: 'oneOf',
      schema: { type: 'object', properties: { s: { oneOf: [{ pattern: '^a' }, { pattern: 'b$' }] } } },
      values: [{ s: 'ab' }, { s: 'ac' }, { s: 'cb' }, { s: 'c' }],
    },
    {
      name: 'if',
      schema: { type: 'object', properties: { s: { type: 'string', if: { pattern: '^a' }, then: { minLength: 3 }, else: { maxLength: 1 } } } },
      values: [{ s: 'abc' }, { s: 'ab' }, { s: 'b' }, { s: 'bc' }],
    },
    {
      name: 'maxContains',
      schema: { type: 'object', properties: { a: { type: 'array', contains: { pattern: '^a' }, maxContains: 1 } } },
      values: [{ a: ['a', 'b'] }, { a: ['a', 'ab'] }, { a: ['b'] }],
    },
    {
      name: 'patternProperties',
      schema: { type: 'object', patternProperties: { '^n': { type: 'integer' } }, additionalProperties: false, unevaluatedProperties: false },
      values: [{ n1: 1 }, { n1: 'x' }, { m: 1 }],
    },
    {
      name: 'unevaluatedProperties through allOf',
      schema: { type: 'object', allOf: [{ patternProperties: { '^n': true } }], unevaluatedProperties: false },
      values: [{ n1: 1 }, { m: 1 }],
    },
    {
      name: 'a reference under not',
      schema: { type: 'object', $defs: { x: { pattern: '^x' } }, properties: { s: { not: { $ref: '#/$defs/x' } } } },
      values: [{ s: 'a' }, { s: 'xa' }],
    },
    {
      name: 'contains holding only a pattern, beside unevaluatedItems',
      schema: { type: 'array', prefixItems: [{ type: 'string' }], contains: { pattern: '^z' }, unevaluatedItems: false },
      values: [['a', 'zz'], ['a', 'b'], ['zz']],
    },
    {
      name: 'contains in allOf, beside unevaluatedItems',
      schema: { type: 'array', prefixItems: [{ type: 'string' }], allOf: [{ contains: { pattern: '^z' } }], unevaluatedItems: false },
      values: [['a', 'zz'], ['a', 'b']],
    },
    {
      name: 'contains left with only a description',
      schema: { type: 'array', contains: { description: 'z', pattern: '^z' }, unevaluatedItems: false },
      values: [['zz'], ['a']],
    },
    {
      name: 'contains with a refused not, beside unevaluatedItems',
      schema: { type: 'array', prefixItems: [true], contains: { not: { pattern: '^a' } }, unevaluatedItems: false },
      values: [['a', 'b'], ['a', 'a']],
    },
    {
      name: 'contains holding only patternProperties, beside unevaluatedItems',
      schema: { type: 'array', prefixItems: [true], contains: { patternProperties: { '^a': { type: 'string' } } }, unevaluatedItems: false },
      values: [[1, { a: 'x' }], [{ a: 1 }]],
    },
    {
      name: 'emptied items, prefixItems, properties, then, else and anyOf branches',
      schema: {
        type: 'object',
        properties: {
          i: { type: 'array', items: { pattern: '^i' }, unevaluatedItems: false },
          p: { type: 'array', prefixItems: [{ pattern: '^p' }], unevaluatedItems: false },
          o: { type: 'object', properties: { q: { pattern: '^q' } }, unevaluatedProperties: false },
          t: { if: { type: 'string' }, then: { pattern: '^t' }, else: { pattern: '^e' } },
          a: { type: 'object', anyOf: [{ properties: { b: { pattern: '^b' } } }], unevaluatedProperties: false },
        },
      },
      values: [{ i: ['ii'], p: ['pp'], o: { q: 'qq' }, t: 'tt', a: { b: 'bb' } }, { i: ['x'] }, { p: ['x'] }, { o: { q: 'x' } }, { t: 'x' }, { a: { b: 'x' } }],
    },
  ];
  for (const c of cases) {
    it(`relaxes, never tightens: ${c.name}`, () => {
      const relaxed = relaxPatterns(c.schema);
      const { check } = patternCheck(c.schema);
      for (const v of c.values) {
        const whole = jsValid(c.schema, v);
        if (whole) expect(jsValid(relaxed, v), JSON.stringify(v)).toBe(true);
        expect(check!(v) === undefined, JSON.stringify(v)).toBe(whole);
      }
      // Each case has a value the whole schema refuses and one it accepts.
      expect(c.values.some((v) => jsValid(c.schema, v))).toBe(true);
      expect(c.values.some((v) => !jsValid(c.schema, v))).toBe(true);
    });
  }
});
