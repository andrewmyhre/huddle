// Regular expressions in an output schema (IMM-2195). The CLI checks a
// structured reply with Ajv and JavaScript's backtracking RegExp, with no way
// to swap the engine, and measured under Bun's JavaScriptCore one pattern
// costs minutes on one string: `^\d*\d*\d*\d*x$` on 800 digits took 37 s,
// unanchored `[a-z]+x` on 80,000 characters 7 s and growing with the square
// of the length. So the SDK never sees a pattern: relaxPatterns removes them
// from the schema it is given, and patternCheck checks the reply against the
// whole schema afterwards, with Ajv on RE2 (re2js), whose time is linear in
// the string. A mismatch fails the turn; the SDK cannot retry on it, because
// it never knew.
//
// Huddle refuses at submit a pattern that RE2 and ECMA-262 would read
// differently (server/schemaregex.go), so checking with RE2 gives the answer
// JSON Schema means.

import { createRequire } from 'node:module';
import { RE2JS } from 're2js';
import type { ValidateFunction } from 'ajv';
import type { JsonObject, JsonValue } from '@bufbuild/protobuf';

const require = createRequire(import.meta.url);

type JsonSchema = JsonValue;

/** Keywords whose values are data, never schemas: nothing in them is changed. */
const DATA_KEYWORDS = new Set(['const', 'enum', 'default', 'examples']);
/** Keywords whose value is one schema (or, for items in older drafts, a list). */
const SCHEMA_KEYWORDS = new Set([
  'additionalProperties',
  'propertyNames',
  'unevaluatedItems',
  'additionalItems',
  'contentSchema',
  'then',
  'else',
  'items',
  'contains',
]);
/** Keywords whose value is a list of schemas, all of which apply. */
const SCHEMA_LIST_KEYWORDS = new Set(['allOf', 'anyOf', 'prefixItems']);
/** Keywords whose value maps names to schemas. */
const SCHEMA_MAP_KEYWORDS = new Set(['properties', '$defs', 'definitions', 'dependentSchemas', 'dependencies']);

/**
 * Keywords Ajv applies. A schema with none of them is one Ajv treats as
 * always valid and skips, and a skipped contains marks no item evaluated, so
 * unevaluatedItems would then refuse items the original let through.
 */
const APPLYING_KEYWORDS = new Set([
  'type', 'enum', 'const', 'multipleOf', 'maximum', 'exclusiveMaximum', 'minimum', 'exclusiveMinimum',
  'maxLength', 'minLength', 'pattern', 'maxItems', 'minItems', 'uniqueItems', 'maxContains', 'minContains',
  'maxProperties', 'minProperties', 'required', 'dependentRequired', 'dependencies', 'allOf', 'anyOf',
  'oneOf', 'not', 'if', 'items', 'prefixItems', 'additionalItems', 'contains', 'properties',
  'patternProperties', 'additionalProperties', 'propertyNames', 'unevaluatedItems',
  'unevaluatedProperties', 'dependentSchemas', '$ref', '$dynamicRef', '$recursiveRef',
]);

function isObject(v: unknown): v is JsonObject {
  return v !== null && typeof v === 'object' && !Array.isArray(v);
}

/**
 * Whether v holds a regular expression or a reference anywhere, data
 * included. It overcounts on purpose: what it flags is only relaxed more
 * than it needs to be, which costs the SDK guidance, never correctness.
 */
function mentions(v: unknown, uneval: boolean): boolean {
  if (Array.isArray(v)) return v.some((e) => mentions(e, uneval));
  if (!isObject(v)) return false;
  for (const [k, e] of Object.entries(v)) {
    if (k === 'pattern' && typeof e === 'string') return true;
    if (k === 'patternProperties' && isObject(e)) return true;
    if (k === '$ref' || k === '$dynamicRef' || k === '$recursiveRef') return true;
    if (uneval && k === 'unevaluatedProperties') return true;
    if (mentions(e, uneval)) return true;
  }
  return false;
}

/** Whether schema has a pattern or patternProperties anywhere. */
export function hasPatterns(schema: unknown): boolean {
  if (Array.isArray(schema)) return schema.some(hasPatterns);
  if (!isObject(schema)) return false;
  for (const [k, e] of Object.entries(schema)) {
    if (k === 'pattern' && typeof e === 'string') return true;
    if (k === 'patternProperties' && isObject(e)) return true;
    if (hasPatterns(e)) return true;
  }
  return false;
}

function hasPatternProperties(v: unknown): boolean {
  if (Array.isArray(v)) return v.some(hasPatternProperties);
  if (!isObject(v)) return false;
  return Object.entries(v).some(([k, e]) => (k === 'patternProperties' && isObject(e)) || hasPatternProperties(e));
}

/** Add s to obj's allOf, making one if there is none. */
function addAllOf(obj: JsonObject, s: JsonSchema): void {
  const all = obj.allOf;
  obj.allOf = Array.isArray(all) ? [...all, s] : [s];
}

/**
 * The schema the SDK is given: schema with no pattern and no
 * patternProperties, and every value schema accepts still accepted (a
 * relaxation), so the SDK never refuses a reply patternCheck would pass.
 * Removing a constraint relaxes only where it applies positively, so where
 * one sits under a negation or a condition, the construct around it goes
 * instead:
 *
 * - `pattern`: removed.
 * - `patternProperties`: removed, with the same schema's
 *   `additionalProperties` (the names it matched would otherwise fall to it)
 *   and every `unevaluatedProperties` (it marked names evaluated).
 * - `not` over a pattern or a reference: removed.
 * - `oneOf` with one: becomes `anyOf` (exactly one may no longer hold).
 * - `if` with one: `if`/`then`/`else` become anyOf of (if and then) and
 *   else, which every value that passed the original passes, with the same
 *   annotations.
 * - `maxContains` whose `contains` has one: removed (more items may match).
 *
 * A schema left with no keyword Ajv applies gets `not: false`, which accepts
 * everything but is not skipped: Ajv skips an always-valid `contains` and
 * then marks no item evaluated, so `{contains: {pattern}}` relaxed to
 * `{contains: {}}` would tighten an `unevaluatedItems: false` beside it.
 *
 * A schema with no pattern is returned as it is. The input is not modified.
 */
export function relaxPatterns(schema: JsonObject): JsonObject {
  if (!hasPatterns(schema)) return schema;
  const uneval = hasPatternProperties(schema);
  const relax = (s: JsonSchema): JsonSchema => {
    if (!isObject(s)) return s;
    const out: JsonObject = {};
    let dropAdditional = false;
    let removed = false;
    let oneOf: JsonSchema[] | undefined;
    for (const [k, v] of Object.entries(s)) {
      if (DATA_KEYWORDS.has(k)) {
        out[k] = v;
      } else if (k === 'pattern' && typeof v === 'string') {
        removed = true;
      } else if (k === 'patternProperties' && isObject(v)) {
        dropAdditional = removed = true;
      } else if (k === 'unevaluatedProperties' && uneval) {
        removed = true; // see patternProperties
      } else if (k === 'not') {
        if (!mentions(v, uneval)) out[k] = v;
        else removed = true;
      } else if (k === 'oneOf' && Array.isArray(v)) {
        if (v.some((b) => mentions(b, uneval))) oneOf = v.map(relax);
        else out[k] = v;
      } else if (k === 'if' || k === 'then' || k === 'else') {
        // below, together
      } else if (k === 'maxContains') {
        if (!mentions(s.contains, uneval)) out[k] = v;
        else removed = true;
      } else if (SCHEMA_LIST_KEYWORDS.has(k) && Array.isArray(v)) {
        out[k] = v.map(relax);
      } else if (SCHEMA_MAP_KEYWORDS.has(k) && isObject(v)) {
        out[k] = Object.fromEntries(Object.entries(v).map(([n, e]) => [n, relax(e)]));
      } else if (SCHEMA_KEYWORDS.has(k)) {
        out[k] = Array.isArray(v) ? v.map(relax) : relax(v);
      } else if (Array.isArray(v)) {
        // An unknown keyword is never applied, but a $ref may point into it.
        out[k] = v.map((e) => (isObject(e) ? relax(e) : e));
      } else {
        out[k] = relax(v);
      }
    }
    if (dropAdditional) delete out.additionalProperties;
    if (oneOf) {
      if (out.anyOf === undefined) out.anyOf = oneOf;
      else addAllOf(out, { anyOf: oneOf });
    }
    if ('if' in s) {
      if (mentions(s.if, uneval)) {
        addAllOf(out, { anyOf: [{ allOf: [relax(s.if as JsonSchema), relax((s.then ?? true) as JsonSchema)] }, relax((s.else ?? true) as JsonSchema)] });
      } else {
        out.if = s.if as JsonSchema;
        if ('then' in s) out.then = relax(s.then as JsonSchema);
        if ('else' in s) out.else = relax(s.else as JsonSchema);
      }
    } else {
      // then and else without if are never applied.
      if ('then' in s) out.then = relax(s.then as JsonSchema);
      if ('else' in s) out.else = relax(s.else as JsonSchema);
    }
    if (removed && !Object.keys(out).some((k) => APPLYING_KEYWORDS.has(k))) out.not = false;
    return out;
  };
  return relax(schema) as JsonObject;
}

/**
 * Ajv's regular expression engine: RE2, so a check is linear in the string.
 * toString matters: Ajv keys its compiled patterns by it (usePattern), so
 * without one every pattern in a schema would share the first's.
 */
function re2(pattern: string): { test: (s: string) => boolean; toString: () => string } {
  const re = RE2JS.compile(pattern);
  return { test: (s: string) => re.test(s), toString: () => `re2:${pattern}` };
}
re2.code = 're2js';

type AjvClass = new (opts: Record<string, unknown>) => { compile: (s: unknown) => ValidateFunction };

/** The Ajv class for the draft schema's $schema names, or undefined for one it does not know. */
function ajvFor(schema: JsonObject): AjvClass | undefined {
  const id = typeof schema.$schema === 'string' ? schema.$schema : '';
  if (id === '' || id.includes('/draft/2020-12/')) return require('ajv/dist/2020').Ajv2020 as AjvClass;
  if (id.includes('/draft/2019-09/')) return require('ajv/dist/2019').Ajv2019 as AjvClass;
  if (id.includes('/draft-07/') || id.includes('/draft-06/')) return require('ajv').Ajv as AjvClass;
  if (id.includes('/draft-04/')) return require('ajv-draft-04') as AjvClass;
  return undefined;
}

/** The longest reason patternCheck gives, so a long path or message cannot swamp the turn's error. */
const MAX_REASON = 500;

/** The prefix of a reason for a reply patternCheck refused. */
export const PATTERN_MISMATCH_REASON = 'The structured reply does not match the output schema';

/** What patternCheck makes of a schema. */
export interface PatternCheck {
  /** Why a reply fails the schema, or undefined when it passes. */
  check?: (value: unknown) => string | undefined;
  /** Why the check could not be built: the turn cannot run. */
  problem?: string;
}

/**
 * The check a structured reply gets after the SDK's, for a schema with
 * patterns: the whole schema, by Ajv on RE2. A schema with none needs no
 * check, since the SDK saw all of it. It is compiled once, here.
 */
export function patternCheck(schema: JsonObject): PatternCheck {
  if (!hasPatterns(schema)) return {};
  const AjvC = ajvFor(schema);
  if (!AjvC) return { problem: `The harness cannot check the output schema's patterns: it does not know $schema ${JSON.stringify(schema.$schema)}`.slice(0, MAX_REASON) };
  let validate: ValidateFunction;
  try {
    // strict false: unknown keywords and formats are ignored, as Huddle
    // only compiled the schema; validateSchema false: Huddle checked it.
    const ajv = new AjvC({ strict: false, validateSchema: false, allErrors: false, logger: false, code: { regExp: re2 } });
    validate = ajv.compile(schema);
  } catch (err) {
    return { problem: `The harness cannot check the output schema's patterns: ${String(err instanceof Error ? err.message : err)}`.slice(0, MAX_REASON) };
  }
  return {
    check: (value) => {
      if (validate(value)) return undefined;
      const e = validate.errors?.[0];
      const where = e?.instancePath || '/';
      const why = e?.message ?? 'it does not match';
      return `${PATTERN_MISMATCH_REASON} at ${where}: ${why}. Huddle checks the schema's regular expressions after the reply, so the SDK did not retry`.slice(0, MAX_REASON);
    },
  };
}
