// Launch profiles (IMM-2883, IMM-2892, part of epic IMM-2889): a named bundle a
// dispatch asks for, which narrows what a child starts with. The SERVER
// resolves the name through the project's effective profiles and passes the
// result as env: HUDDLE_PROFILE (the name), HUDDLE_PROFILE_TOOLS (the tools)
// and HUDDLE_PROFILE_PROMPT (the system prompt). The harness knows no profile
// names of its own: it applies what it is given. A profile only removes: it
// never offers a tool, server or prompt the default launch lacks, so a child
// still has nothing its parent does not.
//
//   - tools: set, they are the SDK tools the model is offered (Options.tools;
//     an empty list is none). Unset, the launch default. mcp__ names are
//     dropped: a profile launch has no MCP server, so they name nothing;
//   - prompt: non-empty, it REPLACES the SDK's claude_code preset (a string
//     Options.systemPrompt; the project's agent instructions are still
//     appended, they are the project's own rules). Empty, the default prompt;
//   - no MCP server (so no dispatch_agent and no project server), and no
//     skills, whatever else the profile says.
//
// The permission rules are the launch's own (the child still asks or is
// denied exactly as its parent's mode says): a profile narrows tools, it does
// not grant them.

/** The env var the server sets on a child launched under a profile: its name. */
export const PROFILE_ENV = 'HUDDLE_PROFILE';

/** The profile's tool names, comma separated. Unset is the launch default; set and empty is no tools. */
export const PROFILE_TOOLS_ENV = 'HUDDLE_PROFILE_TOOLS';

/** The profile's system prompt. Unset or empty is the default prompt. */
export const PROFILE_PROMPT_ENV = 'HUDDLE_PROFILE_PROMPT';

/** What a profile changes about a launch. */
export interface Profile {
  /** The tools the model is offered and may run (Options.tools); undefined is the launch default. */
  tools: readonly string[] | undefined;
  /** The system prompt that replaces the SDK's default; '' keeps the default. */
  systemPrompt: string;
}

/** The profile name in HUDDLE_PROFILE: undefined when unset or empty. */
export function parseProfile(raw: string | undefined): string | undefined {
  const name = raw?.trim() ?? '';
  return name === '' ? undefined : name;
}

/**
 * The tool list in HUDDLE_PROFILE_TOOLS: undefined when unset (the launch
 * default), else the trimmed, distinct, non-empty names, in order. Set and
 * empty is an empty list: no tools.
 */
export function parseProfileTools(raw: string | undefined): string[] | undefined {
  if (raw === undefined) return undefined;
  return [...new Set(raw.split(',').map((s) => s.trim()).filter((s) => s.length > 0))];
}

/** The profile a launch runs under, from its parts; undefined for no profile. */
export function profileOf(name: string | undefined, tools: readonly string[] | undefined, systemPrompt: string | undefined): Profile | undefined {
  if (name === undefined || name === '') return undefined;
  return { tools, systemPrompt: systemPrompt ?? '' };
}
