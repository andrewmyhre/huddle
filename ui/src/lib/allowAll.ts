import { ApiError, type LabPermissionRequest, type PermissionAnswer } from '$lib/api';

/**
 * Allow all pending prompts (IMM-2582). It is the existing per-request answer
 * route called once for each prompt the person was shown, not a server batch:
 * the hub records the first answer to a request and refuses a second, so a
 * request answered meanwhile comes back 409 and is skipped, never answered
 * twice or answered wrongly; and a batch that let the server pick the set could
 * allow a prompt that arrived after the confirm, which the person never saw.
 * The set is fixed when the confirm opens.
 */

/** The prompts the confirm lists: held and not yet answered, in view order. */
export function pendingToAllow(held: Map<string, LabPermissionRequest>): LabPermissionRequest[] {
	return [...held.values()].filter((p) => !p.answered);
}

const DETAIL_KEYS = ['command', 'file_path', 'path', 'url', 'pattern'];

/**
 * One line for a prompt: the tool and the command, path or address it was asked with, so the person sees what
 * they are approving (IMM-2582). An input the harness cut (`input_truncated`) is not whole JSON: its first such
 * field is read from the start of the text, or the start of the text itself, and the line ends "(truncated)".
 * An input that is not JSON shows its text.
 */
export function promptSummary(p: LabPermissionRequest): string {
	const raw = p.input_json ?? '';
	let detail = '';
	try {
		const input = JSON.parse(raw) as Record<string, unknown>;
		const pick = DETAIL_KEYS.find((k) => typeof input[k] === 'string');
		detail = pick ? String(input[pick]) : raw;
	} catch {
		const m = new RegExp(`"(?:${DETAIL_KEYS.join('|')})"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)`).exec(raw);
		detail = m ? m[1] : raw;
	}
	const text = detail.replace(/\s+/g, ' ').trim();
	const short = text.length > 120 ? `${text.slice(0, 117)}...` : text;
	const line = short ? `${p.tool_name}: ${short}` : p.tool_name;
	return p.input_truncated ? `${line} (truncated)` : line;
}

export type AllowAllResult = {
	/** Request ids allowed. */
	allowed: string[];
	/** No longer pending (404 or 409): answered by someone else, or its agent ended. */
	skipped: string[];
	/** Not allowed for another reason, with the reason. */
	failed: { id: string; reason: string }[];
};

/**
 * Allow each request in order with `allow`. A request that is no longer
 * pending is skipped and reported. A 403 stops the run (every later one would
 * be refused too) and reports the rest as failed, so nothing is silent.
 */
export async function allowAll(
	ids: string[],
	allow: (requestID: string, a: PermissionAnswer) => Promise<boolean>
): Promise<AllowAllResult> {
	const out: AllowAllResult = { allowed: [], skipped: [], failed: [] };
	for (let i = 0; i < ids.length; i++) {
		const id = ids[i];
		try {
			// Only a send that happened counts: the answer says false when it returned without sending.
			if (await allow(id, { allow: true })) out.allowed.push(id);
			else out.failed.push({ id, reason: 'The session is no longer open.' });
		} catch (e) {
			if (e instanceof ApiError && (e.status === 404 || e.status === 409)) {
				out.skipped.push(id);
			} else if (e instanceof ApiError && e.status === 403) {
				for (const rest of ids.slice(i)) out.failed.push({ id: rest, reason: 'You do not have permission to answer prompts.' });
				return out;
			} else {
				out.failed.push({ id, reason: 'Could not send the answer.' });
			}
		}
	}
	return out;
}

/** The result in a sentence for the person. */
export function allowAllMessage(r: AllowAllResult): string {
	const parts = [`Allowed ${r.allowed.length}.`];
	if (r.skipped.length > 0) parts.push(`${r.skipped.length} no longer waiting, skipped.`);
	if (r.failed.length > 0) parts.push(`${r.failed.length} not allowed: ${r.failed[0].reason}`);
	return parts.join(' ');
}
