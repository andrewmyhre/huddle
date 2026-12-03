import { describe, expect, it } from 'vitest';
import { MIN_SECRET_LINE_LENGTH, redactionValues } from './redact-values.js';

const BODY = [
  'MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj',
  'MMrXDcYNJLbzHgRMhWfNvtJ6DvZhZbSGsX0ZRtvgeD4cHQpGMBYV3S9/9D3cYdEF',
  'Hb7pCGdl3YbqTr8oPRjOQ6V5RlRBfLq0x0d0p3s8W3H6v9GzN2xwWzPO3oVF1LLG',
];
const PEM = ['-----BEGIN PRIVATE KEY-----', ...BODY, '-----END PRIVATE KEY-----'].join('\n') + '\n';

describe('redactionValues (IMM-2611)', () => {
  it('leaves a single-line secret unchanged', () => {
    expect(redactionValues(['sk-live-abc123def456'])).toEqual(['sk-live-abc123def456']);
  });

  it('returns the whole value first, then each long line of a multi-line one', () => {
    const out = redactionValues([PEM]);
    expect(out[0]).toBe(PEM);
    for (const line of BODY) expect(out).toContain(line);
  });

  it('drops short lines and trims the rest', () => {
    const out = redactionValues(['short\n}\n   padded-line-of-sixteen-plus   \n']);
    expect(out).toContain('padded-line-of-sixteen-plus');
    expect(out).not.toContain('short');
    expect(out).not.toContain('}');
    expect(MIN_SECRET_LINE_LENGTH).toBe(16);
  });

  it('removes duplicates and empty values', () => {
    expect(redactionValues(['', 'dup-secret-value-1', 'dup-secret-value-1'])).toEqual(['dup-secret-value-1']);
  });
});
