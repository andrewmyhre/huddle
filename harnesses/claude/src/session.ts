// Which SDK session this harness runs (IMM-2010).
//
// Huddle launches a fresh container for each stretch of a session and
// hands every one of them the same HUDDLE_SESSION_ID (the session id, a
// uuid). The SDK keeps its transcripts under $CLAUDE_CONFIG_DIR/projects/,
// keyed by the working directory, and Huddle mounts the project's sessions
// volume as CLAUDE_CONFIG_DIR and its files volume as the working directory,
// both at fixed paths. So a later container finds the transcript an earlier
// one wrote: when it is there the session is resumed (Options.resume), and
// when it is not, the first container starts the session under that id
// (Options.sessionId), so the next one can find it.

import { getSessionMessages } from '@anthropic-ai/claude-agent-sdk';

/** HUDDLE_SESSION_ID: the SDK session this harness runs. */
export const SESSION_ID_ENV = 'HUDDLE_SESSION_ID';

/** The SDK session to run: resumed when its transcript exists, else started under id. */
export interface SessionChoice {
  id: string;
  resume: boolean;
}

/** Reads a session's transcript; getSessionMessages, or a test's fake. */
export type TranscriptLookup = (id: string, options: { dir: string }) => Promise<unknown[]>;

/**
 * Decide how to run session id in cwd. No id is no choice: the SDK picks a
 * fresh session id, as before IMM-2010. A lookup that fails is reported and
 * also leaves the choice to the SDK, so the harness still runs, without the
 * earlier turns.
 */
export async function chooseSession(
  id: string | undefined,
  cwd: string,
  onError: (err: unknown) => void,
  lookup: TranscriptLookup = getSessionMessages,
): Promise<SessionChoice | undefined> {
  if (!id) return undefined;
  try {
    const messages = await lookup(id, { dir: cwd });
    return { id, resume: messages.length > 0 };
  } catch (err) {
    onError(new Error(`${SESSION_ID_ENV}: could not read the session's transcript, starting a new session: ${String(err)}`));
    return undefined;
  }
}
