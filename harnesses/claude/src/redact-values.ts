/**
 * The strings the harness redacts out of its output (IMM-2611).
 *
 * A multi-line secret (a PEM key) reaches the agent's output a line at a
 * time: `head -3 key.pem` prints three lines, and a log writes one line per
 * record. A whole-value match never sees such an excerpt, so each long line
 * of a multi-line secret is redacted on its own as well. The whole values
 * come first, so a value is replaced whole before its lines are looked at.
 *
 * A line counts when it is at least MIN_SECRET_LINE_LENGTH characters after
 * trimming. Shorter lines (a bare `}` or an empty line) are left alone, so
 * ordinary text is not blanked. The `-----BEGIN ...-----` and `-----END ...-----`
 * boundary lines are long enough and are redacted too; that is deliberate,
 * since a boundary in output tells a reader a key was there.
 */
export const MIN_SECRET_LINE_LENGTH = 16;

export function redactionValues(secrets: readonly string[]): string[] {
  const whole = [...new Set(secrets.filter((s) => s.length > 0))];
  const lines = new Set<string>();
  for (const secret of whole) {
    if (!/[\r\n]/.test(secret)) continue;
    for (const raw of secret.split(/\r\n|\r|\n/)) {
      const line = raw.trim();
      if ([...line].length >= MIN_SECRET_LINE_LENGTH && !whole.includes(line)) lines.add(line);
    }
  }
  const byLength = [...lines].sort((a, b) => b.length - a.length);
  return [...whole, ...byLength];
}
