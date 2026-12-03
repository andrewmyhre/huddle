/**
 * What a user message carries beyond its text (IMM-2403): the temperature
 * and output schema it was sent with, and the turn's structured reply. Read
 * from the message's JSON as the API returns it; every value is agent or
 * user data, so the view shows it as plain text only.
 */
export type MessageExtras = {
	temperature?: number;
	schema?: string;
	structured?: string;
};

function pretty(v: unknown): string {
	try {
		return JSON.stringify(v, null, 2) ?? '';
	} catch {
		return String(v);
	}
}

/** The extras of a message, or null when it has none. */
export function messageExtrasOf(message: unknown): MessageExtras | null {
	if (!message || typeof message !== 'object') return null;
	const m = message as Record<string, unknown>;
	const out: MessageExtras = {};
	if (typeof m.temperature === 'number') out.temperature = m.temperature;
	if (m.output_schema !== null && m.output_schema !== undefined) out.schema = pretty(m.output_schema);
	if (m.structured_output !== null && m.structured_output !== undefined) out.structured = pretty(m.structured_output);
	return Object.keys(out).length > 0 ? out : null;
}
