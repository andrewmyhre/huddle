/**
 * IMM-2719: a model capability error is permanent, not "usually temporary".
 *
 * The provider error's kind and message are the Agent SDK's own, passed
 * through verbatim (docs/harness-contract.md), so Huddle does not rewrite the
 * contract. The UI classifies the error from its text instead: a gateway such
 * as llama.cpp answers 500 for "this model takes no images", the SDK files it
 * under server_error and appends "This is a server-side issue, usually
 * temporary - try again in a moment", and retrying fails every time while the
 * image stays in the conversation. Match on the body, never the status.
 *
 * The SDK's retry notices carry no body (only kind and status), so only the
 * final error can be classified here; whether the SDK itself retries a
 * capability error is the SDK's and is not changed by this.
 */

/** One known spelling of "this model cannot take this input". */
type CapabilityPattern = { source: string; pattern: RegExp };

/** Known image-input refusals. Add a row per source, keep it a table. */
export const IMAGE_CAPABILITY_PATTERNS: CapabilityPattern[] = [
	{ source: 'llama.cpp', pattern: /image input is not supported/i },
	{ source: 'llama.cpp (no projector)', pattern: /provide the mmproj/i },
	{ source: 'OpenAI style and Ollama', pattern: /does not support image/i },
	{ source: 'OpenAI style (image_url)', pattern: /image_url is only supported by certain models/i },
];

/** What the person reads instead of the SDK's text and its "try again" advice. */
export const IMAGE_CAPABILITY_MESSAGE =
	"This model can't read images. Remove the image, or change the session's model.";

/** True when the error text says the model cannot take an image. */
export function isImageCapabilityError(text: string | undefined): boolean {
	if (!text) return false;
	return IMAGE_CAPABILITY_PATTERNS.some((p) => p.pattern.test(text));
}

/**
 * IMM-2788: llama.cpp answers 500 when the model's Jinja chat template
 * raises on the request ("Unexpected item type in content", "Jinja Exception:
 * ..."). The history is sent unchanged on every retry, so it fails every time,
 * and the SDK's "usually temporary - try again" is wrong. Match on the body,
 * never the status.
 */
export const CHAT_TEMPLATE_PATTERN = /jinja exception|raise_exception/i;

/** What the person reads instead of the SDK's text for a chat template error. */
export const CHAT_TEMPLATE_MESSAGE =
	"This model's chat template rejected the request, so retrying will not help. Start a new session (this one's history keeps the rejected content) or change the model.";

/** True when the error text says the model's chat template raised. */
export function isChatTemplateError(text: string | undefined): boolean {
	return !!text && CHAT_TEMPLATE_PATTERN.test(text);
}

/** True when the text is a permanent error this module words itself. */
export function isPermanentProviderError(text: string | undefined): boolean {
	return isImageCapabilityError(text) || isChatTemplateError(text);
}

/**
 * The text to show for a provider error: the permanent wording when the body
 * says so (a missing image capability, a rejecting chat template), else the
 * SDK's message as it came (a real transient 5xx keeps its advice).
 *
 * The server records "no images" for the session's (provider, model) when
 * it receives this event (IMM-2718, noteCapabilityError in
 * server/sessionrun.go), so the composer gates image attachments. Its
 * pattern table, imageCapabilityPatterns in server/modelcaps.go, mirrors
 * IMAGE_CAPABILITY_PATTERNS: keep the two the same.
 */
export function providerErrorText(message: string | undefined): string {
	if (isImageCapabilityError(message)) return IMAGE_CAPABILITY_MESSAGE;
	if (isChatTemplateError(message)) return CHAT_TEMPLATE_MESSAGE;
	return message ?? '';
}

/**
 * IMM-2751: the SDK's own text, to show beneath the friendly wording. Only a
 * classified error has one: an unclassified error already shows its raw text
 * as the line itself, so repeating it would print it twice.
 */
export function rawProviderError(message: string | undefined): string | undefined {
	return message && isPermanentProviderError(message) ? message : undefined;
}
