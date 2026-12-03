import { ApiError, problemText, type ProjectProviderChoices, type RequestItem } from '$lib/api';

/**
 * The interaction rules of the queue actions (Process next, Send now,
 * Redirect, and Cancel in the menu) shared by the session thread (IMM-2404) and the Activity panel (IMM-2784):
 * the accessible names, the confirm wording, the server's refusals and the
 * redirect form's defaults.
 */

/** The prompt cut for a button's accessible name. */
export const excerpt = (r: RequestItem) => (r.prompt.length > 40 ? r.prompt.slice(0, 40) + '...' : r.prompt);

/** The visible words first, then which request, so a list of buttons is not identical ones. */
export const buttonName = (word: string, r: RequestItem) => `${word}, request ${r.n}: ${excerpt(r)}`;

/** The key of one message across sessions. */
export const requestKey = (r: Pick<RequestItem, 'session_id' | 'n'>) => r.session_id + ':' + r.n;

export const CANCEL_CONFIRM = 'This message will not be sent. It stays in the conversation, marked as cancelled.';

export const REDIRECT_NOTE =
	'The whole session switches to this provider and model from its next turn, so every queued message of it goes there.';

/** 404 and 409 mean the queue has moved on: the caller shows the server's text and reloads. */
export const queueMoved = (e: unknown): e is ApiError => e instanceof ApiError && (e.status === 404 || e.status === 409);

/** The text for a refused call: the server's own for the statuses in `shown`, else the generic one. */
export function refusal(e: unknown, shown: number[], fallback: string, generic: string): { text: string; shown: boolean } {
	if (e instanceof ApiError && shown.includes(e.status)) return { text: problemText(e.problem) || fallback, shown: true };
	return { text: generic, shown: false };
}

/** The provider and model the redirect form starts on: the session's own while the project still allows them. */
export function redirectDefaults(c: ProjectProviderChoices, r: Pick<RequestItem, 'provider_id' | 'model'>): { provider: string; model: string } {
	const own = c.providers.find((p) => p.id === r.provider_id) ?? c.providers[0];
	return { provider: own?.id ?? '', model: own && own.models.includes(r.model) ? r.model : (own?.models[0] ?? '') };
}

/** Why the providers could not be loaded. */
export function choicesFailure(e: unknown): string {
	const generic = 'Could not load the providers and models.';
	return e instanceof ApiError ? problemText(e.problem) || generic : generic;
}
