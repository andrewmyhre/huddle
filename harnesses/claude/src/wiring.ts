// How main.ts wires the configuration into the runner and the hub's Hello.
// The runner's options come from the configuration once (runnerOptions),
// and the Hello's capabilities come from the runner, never from the
// configuration again (helloCapabilities), so the Hello can only advertise
// what the runner actually does. IMM-2217: a Hello saying unattended while
// the runner ran attended would let Huddle trust a session that could use
// tools and ask.

import type { HarnessConfig } from './env.js';
import type { AgentsResult, Prompt } from './gen/huddle/harness/v1/harness_pb.js';
import type { AgentsBroker } from './agents.js';
import type { DispatchBroker } from './dispatch.js';
import type { HubOptions } from './hub.js';
import type { McpBroker } from './mcp.js';
import type { SkillBroker } from './skills.js';
import { attachmentsFromWire, type Runner, type RunnerOptions } from './runner.js';

/** The parts of RunnerOptions that do not come from the configuration. */
export type RunnerDeps = Pick<RunnerOptions, 'env' | 'onError' | 'session' | 'dispatch' | 'agents' | 'mcp' | 'skillsPlugin' | 'goal'>;

/** The Runner's options for config. */
export function runnerOptions(config: HarnessConfig, deps: RunnerDeps): RunnerOptions {
  return {
    cwd: config.workdir,
    model: config.model,
    env: deps.env,
    onError: deps.onError,
    allowedTools: config.allowedTools,
    provider: config.provider,
    toolSearchOff: config.toolSearchOff,
    session: deps.session,
    dispatch: deps.dispatch,
    agents: deps.agents,
    // Goals need tools to report with: none for an unattended session or one under a profile (IMM-3058).
    goal: config.unattended || config.profile ? undefined : deps.goal,
    // An unattended session does no MCP work at all (IMM-2676), nor does one under a profile (IMM-2883).
    mcp: config.unattended || config.profile ? undefined : deps.mcp,
    // Skills are a plugin the harness placed at start (IMM-2879); none for an unattended session or one under a profile.
    skillsPlugin: config.unattended || config.profile ? undefined : deps.skillsPlugin,
    askPermission: config.askPermission,
    unattended: config.unattended,
    swapWaitMs: config.swapWaitMs,
    instructions: config.agentInstructions,
    profile: config.profile,
    profileTools: config.profileTools,
    profilePrompt: config.profilePrompt,
  };
}

/**
 * The Hello's capabilities that depend on how the session runs, read from
 * the runner: the tools it lets run, whether it holds calls for a person
 * (permission requests, and questions, which go with them, IMM-2015), and
 * whether it runs unattended.
 */
export function helloCapabilities(
  runner: Runner,
): Required<Pick<HubOptions, 'allowedTools' | 'permissionRequests' | 'questionRequests' | 'unattended' | 'projectPermissionRules' | 'liveMcpServers' | 'liveSessionContext' | 'compactContext' | 'sessionGoal'>> {
  return {
    allowedTools: runner.allowedTools(),
    permissionRequests: runner.holdsCalls(),
    questionRequests: runner.holdsCalls(),
    unattended: runner.unattended(),
    // Only a session that holds calls for a person has prompts to answer by rule (IMM-2417).
    projectPermissionRules: runner.holdsCalls(),
    // The runner changes the live query's MCP servers when it has a broker (IMM-2773).
    liveMcpServers: runner.liveMcpServers(),
    // The harness always has a session file to rewrite, attended or not (IMM-2776).
    liveSessionContext: true,
    // The runner holds the agent to the goal when it has an enforcer (IMM-3058).
    sessionGoal: runner.goalEnforced(),
    // An unattended session takes prompts as written, so /compact cannot run (IMM-2455).
    compactContext: runner.compacts(),
  };
}

/**
 * The hub's onPrompt: each Prompt goes to the runner with its output schema
 * (IMM-2192), its temperature (IMM-2219), whether it is fresh (IMM-2221)
 * and its attachments (IMM-2220), by name. wiring.test.ts fails if a Prompt
 * field other than the id and the text is not passed on.
 */
export function promptHandler(runner: Pick<Runner, 'prompt'>): (p: Prompt) => void {
  return (p) =>
    runner.prompt(p.promptId, p.text, {
      outputSchema: p.outputSchema,
      temperature: p.temperature,
      fresh: p.fresh,
      attachments: attachmentsFromWire(p.attachments),
    });
}

/**
 * The hub's dispatch callback (IMM-2655): a result settles its pending call.
 * A stream ending fails nothing: the server's wait survives a reconnect and
 * answers on the new stream. Calls fail only when the run ends (the runner's
 * stop and query end, and main's exit path).
 */
export function dispatchHandlers(broker: DispatchBroker, agents?: AgentsBroker): Required<Pick<HubOptions, 'onDispatchResult' | 'onAttached'>> & Pick<HubOptions, 'onAgentsResult'> {
  return {
    onDispatchResult: (r) => {
      broker.resolve(r);
    },
    // A detach the server has not answered goes out again on the new stream (IMM-3096).
    // The stream's Attached says whether the server answers agent requests (IMM-3097).
    onAttached: (a) => {
      agents?.setSupported(a.agentControl);
      broker.resendDetaches();
    },
    ...(agents ? { onAgentsResult: (r: AgentsResult) => void agents.resolve(r) } : {}),
  };
}

/** The hub's skill callback (IMM-2879): an answer settles its pending fetch. */
export function skillHandlers(broker: SkillBroker): Required<Pick<HubOptions, 'onSkillBundle'>> {
  return {
    onSkillBundle: (b) => {
      broker.resolve(b);
    },
  };
}

/**
 * The hub's MCP callbacks (IMM-2676): an answer settles its pending request.
 * A stream ending fails none: the server answers on the current stream.
 */
export function mcpHandlers(broker: McpBroker): Required<Pick<HubOptions, 'onMcpListToolsResult' | 'onMcpCallToolResult'>> {
  return {
    onMcpListToolsResult: (r) => {
      broker.resolveList(r);
    },
    onMcpCallToolResult: (r) => {
      broker.resolveCall(r);
    },
  };
}
