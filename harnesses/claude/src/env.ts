// The environment contract for the Claude harness container.
//
// Huddle's local driver injects HUDDLE_HUB_ADDR, HUDDLE_HUB_TOKEN and
// HUDDLE_LAUNCH_ID into the container's env; the rest are optional
// configuration. readEnv parses them into a typed config and fails fast when
// a required variable is missing, naming the variable but never its value so
// a bad launch cannot leak a secret into the logs. secretValues lists the
// values the harness must keep out of its own stdout/stderr.

import { AGENT_INSTRUCTIONS_ENV, ALLOWED_TOOLS_ENV, ASK_PERMISSION_ENV, DEFAULT_SWAP_WAIT_MS, MAX_SWAP_WAIT_MS, MIN_SWAP_WAIT_MS, selectAllowedTools, SWAP_WAIT_ENV, UNATTENDED_ENV } from './runner.js';
import { MCP_SERVERS_ENV, MCP_TOOLS_ENV, parseMcpServers, parseMcpToolSelections } from './mcp.js';
import { SESSION_ID_ENV } from './session.js';
import { parseProfile, parseProfileTools, PROFILE_ENV, PROFILE_PROMPT_ENV, PROFILE_TOOLS_ENV } from './profile.js';
import { parseSkills, SKILLS_ENV, type LaunchSkill } from './skills.js';
import { WORKTREE_ID_ENV } from './worktree.js';

export type Env = Record<string, string | undefined>;

export interface HarnessConfig {
  /** HUDDLE_HUB_ADDR: where to dial the HarnessHub service. */
  hubAddr: string;
  /** HUDDLE_HUB_TOKEN: the per-launch bearer token. A secret. */
  hubToken: string;
  /** HUDDLE_LAUNCH_ID: the launch this container belongs to. */
  launchId: string;
  /** HUDDLE_MODEL: the model to run, or undefined to use the SDK default. */
  model: string | undefined;
  /** HUDDLE_PROVIDER: the provider name; defaults to "anthropic". */
  provider: string;
  /**
   * HUDDLE_TOOL_SEARCH=off: run without tool search whatever the provider
   * (IMM-2835). Set for an anthropic_api_key provider with a custom base URL,
   * which may front a server that cannot take tool_reference blocks.
   */
  toolSearchOff: boolean;
  /** HUDDLE_WORKDIR: the working directory; defaults to process.cwd(). */
  workdir: string;
  /** CLAUDE_CONFIG_DIR: Claude's config dir, or undefined to let Claude pick. */
  claudeConfigDir: string | undefined;
  /**
   * HUDDLE_SESSION_ID: the SDK session to run, shared by every container of
   * one conversation (see session.ts), or undefined (unset or empty) for a
   * fresh one.
   */
  sessionId: string | undefined;
  /**
   * HUDDLE_HARNESS_ALLOWED_TOOLS: the tools this session may run, a subset
   * of ALLOWED_TOOLS (all of it when unset). See selectAllowedTools.
   */
  allowedTools: string[];
  /** The names HUDDLE_HARNESS_ALLOWED_TOOLS asked for outside ALLOWED_TOOLS, ignored. */
  ignoredTools: string[];
  /**
   * HUDDLE_ASK_PERMISSION: hold non-allowlisted tools for the human's decision
   * (IMM-2063) instead of denying them. Off (the default) denies them.
   */
  askPermission: boolean;
  /**
   * HUDDLE_UNATTENDED: run the session unattended (IMM-2217): no tools and
   * nobody asked (see RunnerOptions.unattended). It turns askPermission off.
   */
  unattended: boolean;
  /**
   * HUDDLE_STRUCTURED_SWAP_WAIT_MS: how long a prompt that needs another
   * output format waits for the running query to go quiet (IMM-2192), in
   * milliseconds. Unset, not a whole number, or below MIN_SWAP_WAIT_MS (10000, SETTLE_MS)
   * is DEFAULT_SWAP_WAIT_MS, 0: no bound, the prompt waits while the work is
   * alive (IMM-2201); above MAX_SWAP_WAIT_MS (about 24.8 days, setTimeout's
   * limit) it is MAX_SWAP_WAIT_MS.
   */
  swapWaitMs: number;
  /**
   * HUDDLE_AGENT_INSTRUCTIONS: the text to append to the system prompt
   * (IMM-2566), or undefined (unset or empty). Not a secret: it is the
   * project's own instructions.
   */
  agentInstructions: string | undefined;
  /**
   * HUDDLE_WORKTREE_ID: set only for a dispatched child (IMM-2656): the
   * child's session id, which names its git worktree (see worktree.ts).
   * Undefined (unset or empty) means no worktree.
   */
  worktreeId: string | undefined;
  /**
   * HUDDLE_MCP_SERVERS (IMM-2676): the names of the project's MCP servers
   * this launch may use, valid and distinct. Empty when unset, when no name
   * is valid, and always for an unattended session, which gets no MCP.
   * Names only: the API holds each server's URL and credential.
   */
  mcpServers: string[];
  /** The names HUDDLE_MCP_SERVERS held that are not valid server names, skipped. */
  ignoredMcpServers: string[];
  /**
   * HUDDLE_MCP_TOOLS (IMM-2870): the tools the project selected, by server.
   * A server not in it offers every tool. Always empty for an unattended
   * session. Entries for a server that is not launched are kept: a push may
   * add it.
   */
  mcpToolSelections: Map<string, string[]>;
  /** The names of HUDDLE_MCP_TOOLS entries that could not be read, skipped; "" is the whole value. */
  ignoredMcpToolSelections: string[];
  /**
   * HUDDLE_PROFILE (IMM-2883): the launch profile a dispatched child runs
   * under, as the server resolved it (IMM-2892); undefined (unset or empty) is
   * the default launch. The harness knows no names: any is accepted.
   */
  profile: string | undefined;
  /** HUDDLE_PROFILE_TOOLS: the profile's tools; undefined is the launch default, [] is none. */
  profileTools: string[] | undefined;
  /** HUDDLE_PROFILE_PROMPT: the profile's system prompt; undefined keeps the default. */
  profilePrompt: string | undefined;
  /**
   * HUDDLE_SKILLS (IMM-2879): the session's resolved skills, valid and
   * distinct, each with the content hash its bundle must have. Empty when
   * unset, and always for an unattended session or one under a profile, which get no skills. The
   * bytes are fetched over the hub stream (skills.ts).
   */
  skills: LaunchSkill[];
  /** What HUDDLE_SKILLS held that could not be read (an id, a position, or "(the whole value)"), skipped. */
  ignoredSkills: string[];
}

const REQUIRED = ['HUDDLE_HUB_ADDR', 'HUDDLE_HUB_TOKEN', 'HUDDLE_LAUNCH_ID'] as const;
const DEFAULT_PROVIDER = 'anthropic';

/**
 * Parse the harness environment into a typed config. Throws an Error naming
 * every missing required variable, and never the value of any variable.
 */
export function readEnv(env: Env = process.env): HarnessConfig {
  const missing = REQUIRED.filter((name) => {
    const value = env[name];
    return value === undefined || value === '';
  });
  if (missing.length === 1) {
    throw new Error('missing required environment variable: ' + missing[0]);
  }
  if (missing.length > 1) {
    throw new Error('missing required environment variables: ' + missing.join(', '));
  }

  const profile = parseProfile(env[PROFILE_ENV]);
  const tools = selectAllowedTools(env[ALLOWED_TOOLS_ENV]);
  const unattended = flag(env[UNATTENDED_ENV]);
  const ignoredMcpServers: string[] = [];
  // No MCP server for an unattended session (IMM-2217) or one under a profile (IMM-2883).
  const noMcp = unattended || profile !== undefined;
  const mcpServers = noMcp ? [] : parseMcpServers(env[MCP_SERVERS_ENV], (n) => ignoredMcpServers.push(n));
  const ignoredMcpToolSelections: string[] = [];
  const mcpToolSelections = noMcp ? new Map<string, string[]>() : parseMcpToolSelections(env[MCP_TOOLS_ENV], (n) => ignoredMcpToolSelections.push(n));
  const ignoredSkills: string[] = [];
  const skills = noMcp ? [] : parseSkills(env[SKILLS_ENV], (what) => ignoredSkills.push(what));
  return {
    hubAddr: env['HUDDLE_HUB_ADDR'] as string,
    hubToken: env['HUDDLE_HUB_TOKEN'] as string,
    launchId: env['HUDDLE_LAUNCH_ID'] as string,
    model: env['HUDDLE_MODEL'],
    provider: env['HUDDLE_PROVIDER'] ?? DEFAULT_PROVIDER,
    toolSearchOff: env['HUDDLE_TOOL_SEARCH'] === 'off',
    workdir: env['HUDDLE_WORKDIR'] ?? process.cwd(),
    claudeConfigDir: env['CLAUDE_CONFIG_DIR'],
    sessionId: env[SESSION_ID_ENV] || undefined,
    allowedTools: tools.tools,
    ignoredTools: tools.ignored,
    askPermission: !unattended && flag(env[ASK_PERMISSION_ENV]),
    unattended,
    swapWaitMs: swapWait(env[SWAP_WAIT_ENV]),
    agentInstructions: env[AGENT_INSTRUCTIONS_ENV] || undefined,
    worktreeId: env[WORKTREE_ID_ENV] || undefined,
    mcpServers,
    ignoredMcpServers: noMcp ? [] : ignoredMcpServers,
    mcpToolSelections,
    ignoredMcpToolSelections: noMcp ? [] : ignoredMcpToolSelections,
    profile,
    profileTools: profile === undefined ? undefined : parseProfileTools(env[PROFILE_TOOLS_ENV]),
    profilePrompt: profile === undefined ? undefined : env[PROFILE_PROMPT_ENV] || undefined,
    skills,
    ignoredSkills: noMcp ? [] : ignoredSkills,
  };
}

function flag(raw: string | undefined): boolean {
  return raw === 'true' || raw === '1';
}

function swapWait(raw: string | undefined): number {
  if (raw === undefined || !/^[0-9]+$/.test(raw.trim())) return DEFAULT_SWAP_WAIT_MS;
  const ms = Number(raw.trim());
  // Below the floor every busy swap would fail at once: take the default,
  // no bound.
  if (ms < MIN_SWAP_WAIT_MS) return DEFAULT_SWAP_WAIT_MS;
  return Math.min(ms, MAX_SWAP_WAIT_MS);
}

/**
 * Variable names whose values are credentials (IMM-2409). Tool input and
 * output now leave the harness, so a `env` or `cat` of any credential the
 * container holds must be redacted, not only Anthropic's. A name matches by
 * prefix (ANTHROPIC_, GITHUB_, GH_, AWS_) or by suffix (_TOKEN, _KEY,
 * _SECRET, _PASSWORD, _PASSWD, _CREDENTIALS, which covers _API_KEY).
 * Case-insensitive.
 */
const SECRET_NAME = /^(ANTHROPIC_|GITHUB_|GH_|AWS_)|(_|^)(TOKEN|KEY|SECRET|PASSWORD|PASSWD|CREDENTIALS?)$/i;

/** A credential value shorter than this is not redacted: it is a setting, and would mangle text. */
export const MIN_SECRET_LENGTH = 8;

/**
 * The values the harness must redact from its logs and from tool input and
 * output: the hub token plus every variable whose name looks like a
 * credential (SECRET_NAME) or is a project secret's (HUDDLE_SECRET_NAMES,
 * IMM-2461), and whose value is at least 8 characters. The
 * length floor only drops short settings; longer non-secret values such as
 * ANTHROPIC_BASE_URL are redacted too, which costs nothing but a hidden URL.
 * The server injects only ANTHROPIC_* and HUDDLE_* (server/labenv.go and the
 * runtime drivers), so the wider names cover what a deployment adds.
 */
export function secretValues(env: Env = process.env): string[] {
  const secrets = new Set<string>();
  const token = env['HUDDLE_HUB_TOKEN'];
  if (token) secrets.add(token);
  const projectSecrets = projectSecretNames(env);
  for (const [name, value] of Object.entries(env)) {
    if ((SECRET_NAME.test(name) || projectSecrets.has(name)) && typeof value === 'string' && value.length >= MIN_SECRET_LENGTH) {
      secrets.add(value);
    }
  }
  return [...secrets];
}

/**
 * The names in HUDDLE_SECRET_NAMES (IMM-2461): the project secrets the
 * server put in this launch's environment, comma separated. Their values
 * are redacted whatever the names look like, so `TV_URL` is as hidden
 * as `TV_API_KEY`. The variable carries names only, never values.
 */
export function projectSecretNames(env: Env = process.env): Set<string> {
  const raw = env['HUDDLE_SECRET_NAMES'] ?? '';
  return new Set(raw.split(',').map((n) => n.trim()).filter((n) => n !== ''));
}
