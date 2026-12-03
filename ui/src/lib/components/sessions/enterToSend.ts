/** What a keydown in a composer should do (IMM-2402). */
export type EnterAction = 'send' | 'swallow' | 'pass';

/** The IME's own keyCode for a key it is handling. */
const IME_KEYCODE = 229;

/**
 * Enter sends and Shift+Enter is a newline. Enter that confirms an IME
 * composition (event.isComposing, or keyCode 229 on browsers that clear the
 * flag first) is the IME's and passes through untouched. A plain Enter whose
 * send would be refused (empty, busy) is swallowed: it neither sends nor
 * adds a stray newline to the draft.
 */
export function enterAction(
	e: Pick<KeyboardEvent, 'key' | 'shiftKey' | 'isComposing' | 'keyCode'>,
	canSend: boolean,
	coarsePointer = false
): EnterAction {
	if (e.key !== 'Enter' || e.shiftKey) return 'pass';
	// A phone's Enter is a newline; only the Send button sends there.
	if (coarsePointer) return 'pass';
	if (e.isComposing || e.keyCode === IME_KEYCODE) return 'pass';
	return canSend ? 'send' : 'swallow';
}

/** The onkeydown of a composer's textarea. */
export function enterToSend(e: KeyboardEvent, canSend: boolean, send: () => unknown): void {
	const coarse = typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;
	const a = enterAction(e, canSend, coarse);
	if (a === 'pass') return;
	e.preventDefault();
	if (a === 'send') void send();
}
