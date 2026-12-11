// The harness entry point: wire the mapper, the hub stream and the runner
// into one process. Prompts flow hub to runner; AgentEvents flow runner to
// hub. SIGTERM stops the SDK session, finishes every agent, and exits clean.

import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import type { AgentEvent, DispatchRequested, SkillFetch } from './gen/huddle/harness/v1/harness_pb.js';
import { readEnv, secretValues } from './env.js';
import { redactionValues } from './redact-values.js';
import { once } from './finish.js';
import { AgentsBroker, type AgentsRequest } from './agents.js';
import { DispatchBroker } from './dispatch.js';
import { MCP_SERVERS_ENV, MCP_TOOLS_ENV, brokerFor, type McpSender } from './mcp.js';
import { HubClient } from './hub.js';
import { CliPathError } from './cliPath.js';
import { bundledCli, MODE_ENV, runLoginMode } from './loginMain.js';
import { claudeConfigDir, loadSkills, SKILLS_ENV, SkillBroker, skillsLoadedMessage } from './skills.js';
import { applyFilesUmask } from './umask.js';
import { sdkEnv, startAccountScrub } from './subscription.js';
import { Mapper } from './mapper.js';
import { ALLOWED_TOOLS_ENV, answerFromWire, decisionFromWire, HOOK_NAMES, Runner } from './runner.js';
import { SESSION_CONTEXT_ENV, refreshSessionContext, setRepoSection, writeSessionContext } from './sessionContext.js';
import { chooseSession } from './session.js';
import { BranchWatcher } from './branch.js';
import { GOAL_STOP_LIMIT_ENV, GoalEnforcer, goalStopLimit, parseGoalEnv, SESSION_GOAL_ENV, type GoalSpec } from './goal.js';
import { cloneRepos, describeRepos, parseRepoClones, repoSection, REPO_CLONES_ENV, sendRepoCloneReport } from './repoClone.js';
import { parseVolumeMounts, VOLUME_MOUNTS_ENV } from './volumeMounts.js';
import { claimHeartbeat, createWorktree, endWorktree, reportSharedEarly, sweepWorktrees } from './worktree.js';
import { create } from '@bufbuild/protobuf';
import { GoalOutcomeSchema, GoalProposalSchema, WorktreeReportSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { dispatchHandlers, helloCapabilities, mcpHandlers, promptHandler, runnerOptions, skillHandlers } from './wiring.js';
import type { BranchReport, Prompt } from './gen/huddle/harness/v1/harness_pb.js';

// Secret values that must never reach this process's stdout/stderr.
// Whole values, then the long lines of multi-line ones (IMM-2611).
const SECRETS = redactionValues(secretValues());

// The SDK's exports map does not expose package.json, so resolve the
// package's entry the way Node will load it and read the package.json beside
// it (sdk.mjs sits at the package root). An unreadable version is reported as
// empty rather than failing the launch.
function sdkVersion(): string {
  try {
    const entry = createRequire(import.meta.url).resolve('@anthropic-ai/claude-agent-sdk');
    const pkg = JSON.parse(readFileSync(join(dirname(entry), 'package.json'), 'utf8')) as {
      name?: unknown;
      version?: unknown;
    };
    if (pkg.name !== '@anthropic-ai/claude-agent-sdk') return '';
    return typeof pkg.version === 'string' ? pkg.version : '';
  } catch {
    return '';
  }
}

// Replace every secret value in a log message before it hits stderr.
function scrub(message: string): string {
  let out = message;
  for (const secret of SECRETS) out = out.split(secret).join('[redacted]');
  return out;
}

function report(err: unknown): void {
  const message = err instanceof Error ? err.message : String(err);
  process.stderr.write(`harness: ${scrub(message)}\n`);
}

// The login mode (IMM-2961): a claude-login launch relays the CLI's own
// sign-in and runs no SDK session. A signal cancels the relay, which still
// reports its LoginResult before the process exits.
async function loginMode(): Promise<number> {
  let cancel: (reason: string) => void = () => undefined;
  const onSignal = (signal: string): void => {
    process.stderr.write(`harness: ${signal} received, cancelling the sign-in\n`);
    cancel('the sign-in was cancelled');
  };
  process.on('SIGTERM', () => onSignal('SIGTERM'));
  process.on('SIGINT', () => onSignal('SIGINT'));
  return runLoginMode({
    cliPath: bundledCli(),
    env: process.env,
    log: (line) => process.stderr.write(`harness: ${scrub(line)}\n`),
    onRelay: (c) => (cancel = c),
  });
}

async function main(): Promise<number> {
  if (process.env[MODE_ENV] === 'login') return loginMode();
  // Before anything creates a file: group-writable files for the owner (IMM-2463).
  applyFilesUmask();
  const config = readEnv();
  // A session on a subscription keeps the account out of the project's shared
  // .claude.json (IMM-2958); a no-op for any other launch.
  const stopAccountScrub = startAccountScrub(process.env, claudeConfigDir(), report);
  // IMM-2766: the facts of this session, for the agent's Read tool.
  writeSessionContext(process.env[SESSION_CONTEXT_ENV], undefined, report);
  if (config.ignoredTools.length > 0) {
    // Logged, not fatal: the allowlist only narrows, so an unknown name can
    // only fail to add a tool.
    report(new Error(`${ALLOWED_TOOLS_ENV}: ignoring names outside the default allowlist: ${config.ignoredTools.join(', ')}`));
  }
  // A dispatched child works in its own git worktree when the workspace is a
  // repository (IMM-2656); otherwise it shares the parent's directory.
  // A child that could not get one says why (IMM-2935), sent as soon as the stream is up.
  let sharedReason = '';
  // Worktrees left by hard-killed children (IMM-2660); best effort, never blocks.
  // Claim this id first, so a sibling's sweep sees a resumed child as live.
  const stopHeartbeat = config.worktreeId ? await claimHeartbeat(config.workdir, config.worktreeId, report) : () => undefined;
  const swept = await sweepWorktrees(config.workdir, { onError: report, selfId: config.worktreeId });
  for (const k of swept.kept) report(new Error(`worktree: kept ${k.path} (${k.branch}) from a sub-agent that ended without cleanup: ${k.reason}`));
  const worktree = config.worktreeId
    ? await createWorktree(config.workdir, config.worktreeId, { onError: report, onShared: (r) => (sharedReason = r) })
    : undefined;
  // In the matching subfolder when the workspace is below the repository's root.
  if (worktree) config.workdir = worktree.cwd;
  if (!worktree) stopHeartbeat(); // shared workspace: nothing to protect
  // Before the hub connects, so the first prompt (sent on Hello) runs in the
  // right session.
  const session = await chooseSession(config.sessionId, config.workdir, report);

  const mapper = new Mapper({
    model: config.model ?? '',
    provider: config.provider,
    secrets: SECRETS,
    // A resumed session's first result carries earlier containers' usage.
    resumed: session?.resume === true,
  });

  let hubSend: (ev: AgentEvent) => void = (_ev) => undefined;
  // dispatch_agent's requests go out on the hub stream (IMM-2655); the hub
  // is made below, so the broker reaches it through this late binding.
  let hubDispatch: (req: DispatchRequested) => boolean = () => false;
  let hubDispatchCancel: (requestId: string) => boolean = () => false;
  let hubDispatchDetach: (requestId: string) => boolean = () => false;
  const dispatch = new DispatchBroker(
    (req) => hubDispatch(req),
    undefined,
    (id) => hubDispatchCancel(id),
    undefined,
    (id) => hubDispatchDetach(id),
  );
  // list_agents, read_agent and stop_agent (IMM-3097) go out the same way.
  let hubAgents: (req: AgentsRequest) => boolean = () => false;
  const agents = new AgentsBroker((req) => hubAgents(req));
  // A dispatched child ends with its turn, so it could never receive a
  // detached sub-agent's result: an interrupt cancels its sub-agents (IMM-3096).
  if (config.worktreeId) dispatch.canDetach = false;
  // The project's MCP servers (IMM-2676): a broker whenever the session is attended (a
  // push can add servers to a launch that named none, IMM-2773), so an unattended session does no MCP work.
  if (config.ignoredMcpServers.length > 0) {
    report(new Error(`${MCP_SERVERS_ENV}: ignoring names that are not valid server names: ${config.ignoredMcpServers.join(', ')}`));
  }
  if (config.ignoredMcpToolSelections.length > 0) {
    report(new Error(`${MCP_TOOLS_ENV}: ignoring entries that could not be read: ${config.ignoredMcpToolSelections.map((n) => n || '(the whole value)').join(', ')}`));
  }
  let hubMcp: McpSender = { list: () => false, call: () => false, cancel: () => false };
  const mcp =
    !config.unattended
      ? brokerFor(config, { list: (r) => hubMcp.list(r), call: (r) => hubMcp.call(r), cancel: (id) => hubMcp.cancel(id) }, (line) => process.stderr.write(`harness: ${scrub(line)}\n`))
      : undefined;
  // The session's skills (IMM-2879): fetched over the hub stream once it is up
  // and placed before the first query starts, so the broker reaches the hub
  // through a late binding like the others.
  if (config.ignoredSkills.length > 0) {
    report(new Error(`${SKILLS_ENV}: ignoring entries that could not be read: ${config.ignoredSkills.join(', ')}`));
  }
  let hubSkillFetch: (r: SkillFetch) => boolean = () => false;
  const skillBroker = new SkillBroker((r) => hubSkillFetch(r));
  let skillsPluginDir: string | undefined;
  // The session's git branch (IMM-2952), reported when it changes.
  let hubBranch: (r: BranchReport) => boolean = () => false;
  const branchWatcher = new BranchWatcher(config.workdir, { send: (r) => hubBranch(r), onError: report });
  // The session's goal (IMM-3058): the launch's, then every SessionGoal push.
  // An unattended session or one under a profile has no tool to report with.
  let hubGoalOutcome: (o: { status: string; text: string; goalVersion: string }) => boolean = () => false;
  let hubGoalProposal: (p: { objective: string; criteria: string; note: string }) => boolean = () => false;
  const goal =
    config.unattended || config.profile
      ? undefined
      : new GoalEnforcer({ limit: goalStopLimit(process.env[GOAL_STOP_LIMIT_ENV]), send: (o) => hubGoalOutcome(o), sendProposal: (p) => hubGoalProposal(p) });
  goal?.set(parseGoalEnv(process.env[SESSION_GOAL_ENV]));
  const runner = new Runner(
    mapper,
    runnerOptions(config, { env: sdkEnv(), onError: report, session, dispatch, agents, mcp, skillsPlugin: () => skillsPluginDir, goal }),
    branchWatcher.tap((ev) => hubSend(ev)),
  );
  const onPrompt = promptHandler(runner);
  const early: Prompt[] = [];
  let runnerStarted = false;
  const hub = new HubClient({
    addr: config.hubAddr,
    token: config.hubToken,
    launchId: config.launchId,
    harnessId: config.launchId,
    harnessVersion: sdkVersion(),
    hookNames: [...HOOK_NAMES],
    // What the Hello advertises comes from the runner (wiring.ts).
    ...helloCapabilities(runner),
    // The server sends the first prompt with its Hello, before the skills are
    // placed and the runner has started: it waits here and goes in order.
    onPrompt: (p) => {
      if (runnerStarted) onPrompt(p);
      else early.push(p);
    },
    onSnapshotRequest: (r) => mapper.snapshot(r.requestId),
    onPermissionDecision: (d) => {
      runner.resolvePermission(d.requestId, decisionFromWire(d));
    },
    onQuestionAnswer: (a) => {
      runner.resolveQuestion(a.requestId, answerFromWire(a));
    },
    // A result settles its call (wiring.ts); a stream ending fails none.
    ...dispatchHandlers(dispatch, agents),
    ...(mcp ? mcpHandlers(mcp) : {}),
    ...skillHandlers(skillBroker),
    onPermissionRules: (r) => {
      runner.setProjectRules(r.rules);
    },
    // The whole re-rendered session.md (IMM-2776), written atomically; the
    // system prompt keeps what the query started with until the next query.
    onSessionContext: (c) => {
      refreshSessionContext(c.markdown, undefined, report);
    },
    // The session's whole MCP server list (IMM-2773); the runner applies it between turns.
    onSessionGoal: (g) => {
      const spec: GoalSpec | undefined = g.cleared || g.objective === '' ? undefined : { objective: g.objective, criteria: g.criteria, version: g.version };
      runner.setGoal(spec);
    },
    onMcpServers: (m) => {
      runner.setMcpServers(m.servers.map((s) => ({ name: s.name, tier: s.tier })));
    },
    onInterruptTurn: (i) => {
      // Fire and forget: the turn's outcome is its TurnCompleted. An id
      // that is not the running turn is ignored by the runner.
      runner.interruptTurn(i.turnId, i.detachChildren).catch(report);
    },
    onCompactContext: (c) => {
      // The runner answers with Compaction events carrying the request id,
      // a refusal included (IMM-2455).
      runner.compactContext(c.requestId);
    },
  });
  hubSend = (ev) => hub.send(ev);
  hubBranch = (r) => hub.sendBranchReport(r);
  hubGoalOutcome = (o) => hub.sendGoalOutcome(create(GoalOutcomeSchema, o));
  hubGoalProposal = (p) => hub.sendGoalProposal(create(GoalProposalSchema, p));
  hubDispatch = (req) => hub.sendDispatch(req);
  hubDispatchCancel = (id) => hub.sendDispatchCancel(id);
  hubDispatchDetach = (id) => hub.sendDispatchDetach(id);
  hubAgents = (req) => hub.sendAgents(req);
  hubSkillFetch = (r) => hub.sendSkillFetch(r);
  hubMcp = { list: (r) => hub.sendMcpListTools(r), call: (r) => hub.sendMcpCallTool(r), cancel: (id) => hub.sendMcpCancel(id) };

  // hub.run() resolves only after hub.close() has flushed the stream, and
  // rejects when the hub has been unreachable for too long.
  const hubDone = hub.run().then(
    () => 0,
    (err: unknown) => {
      report(err);
      return 1;
    },
  );

  // Every way out ends the session, finishes open agents and flushes them
  // before the stream closes. The first reason wins, and every caller waits
  // for the flush before it may exit (see finish.ts).
  let stopping = false;
  const finish = once(async () => {
    stopping = true;
    await runner.stop();
    stopAccountScrub();
    if (worktree) {
      // The same rule however the child ended (done, stopped, failed): clean
      // is removed, anything else is kept. Either way the server is told, so
      // a child that ended with no word was killed before it could clean up.
      await endWorktree(
        worktree,
        (k) =>
          hub.sendWorktreeReport(
            k.removed
              ? create(WorktreeReportSchema, { state: 'removed', path: worktree.path, branch: worktree.branch })
              : create(WorktreeReportSchema, { state: 'kept', path: k.path, branch: k.branch, head: k.head, hasCommits: k.hasCommits, dirty: k.dirty, error: k.error }),
          ),
        { onError: report },
      );
    }
    // After endWorktree: a SIGKILL during it must still leave a heartbeat to sweep.
    stopHeartbeat();
    if (!worktree && config.worktreeId) {
      // Told to make one, and shared the workspace instead.
      hub.sendWorktreeReport(create(WorktreeReportSchema, { state: 'shared' }));
    }
    dispatch.failAll();
    agents.failAll();
    mcp?.failAll();
    skillBroker.failAll();
    for (const ev of mapper.finishAll()) hub.send(ev);
    hub.close();
    await hubDone;
  });

  const onSignal = (signal: string): void => {
    process.stderr.write(`harness: ${signal} received, stopping\n`);
    void finish(0).then((code) => process.exit(code));
  };
  process.on('SIGTERM', () => onSignal('SIGTERM'));
  process.on('SIGINT', () => onSignal('SIGINT'));

  // Place the session's skills before the first query: the folder is rebuilt at
  // every start, so a skill switched off since the last one is gone. A skill
  // that fails is skipped and reported; nothing here ends the session.
  const skills = await loadSkills(config.skills, {
    configDir: claudeConfigDir(),
    fetcher: skillBroker,
    log: (line) => process.stderr.write(`harness: ${scrub(line)}\n`),
  });
  skillsPluginDir = skills.pluginDir;
  if (config.skills.length > 0) {
    const msg = skillsLoadedMessage(skills);
    // Best effort: the stream is normally up, as the fetches just used it.
    for (let i = 0; i < 50 && !hub.sendSkillsLoaded(msg) && !stopping; i++) await new Promise((r) => setTimeout(r, 100));
  }
  // The linked repositories (IMM-3041): cloned, or fetched when a resume finds
  // them, before the first turn. A failure is reported and never stops the launch.
  const repoClones = parseRepoClones(process.env[REPO_CLONES_ENV]);
  if (repoClones.ignored.length > 0) report(new Error(`${REPO_CLONES_ENV}: ignoring entries that could not be used: ${repoClones.ignored.join(', ')}`));
  if (repoClones.clones.length > 0 && !stopping) {
    // Each report goes out as it is ready, so the session shows "Cloning x" while it runs (IMM-3043).
    const reports = await cloneRepos(repoClones.clones, {
      scrub,
      log: (line) => process.stderr.write(`harness: ${scrub(line)}\n`),
      onReport: (r) => sendRepoCloneReport(r, (x) => hub.sendRepoCloneReport(x), () => stopping),
    });
    // IMM-3051: tell the agent what actually happened: session.md, the system prompt, the readable directories.
    const outcomes = await describeRepos(reports);
    runner.setRepos(outcomes);
    setRepoSection(repoSection(outcomes), undefined, report);
  }
  // The project volumes the pod mounts (IMM-3182), named in the system prompt.
  const volumeMounts = parseVolumeMounts(process.env[VOLUME_MOUNTS_ENV]);
  if (volumeMounts.ignored.length > 0) report(new Error(`${VOLUME_MOUNTS_ENV}: ignoring entries that could not be used: ${volumeMounts.ignored.join(', ')}`));
  runner.setVolumeMounts(volumeMounts.mounts);
  await reportSharedEarly(sharedReason, (m) => hub.sendWorktreeReport(m), () => stopping);
  // At start, beside the session and never awaited: a slow git must not hold up its start. The stream
  // may not be up yet, so it retries until a report is out.
  void branchWatcher.reportAtStart(() => stopping);
  if (stopping) return finish(0);
  const sessionDone = runner.start().then(() => 'session' as const);
  runnerStarted = true;
  for (const p of early.splice(0)) onPrompt(p);
  const first = await Promise.race([sessionDone, hubDone]);
  if (first === 'session') {
    // The SDK session ended without stop(): nothing can answer prompts now.
    if (!stopping) report(new Error('SDK session ended'));
    return finish(1);
  }
  // The hub gave up (or was closed by a signal, which owns the exit).
  return finish(first);
}

// A startup check that needs no launch environment: `huddle-harness --version`.
if (process.argv.includes('--version')) {
  let cli: string;
  try {
    cli = bundledCli();
  } catch (err) {
    if (err instanceof CliPathError) {
      process.stderr.write(`huddle-harness: ${err.message}\n`);
      process.exit(1);
    }
    cli = `unresolved (${err instanceof Error ? err.message : String(err)})`;
  }
  process.stdout.write(`huddle-harness sdk ${sdkVersion() || 'unknown'} node ${process.version} cli ${cli}\n`);
  process.exit(0);
}

main().then(
  (code) => process.exit(code),
  (err: unknown) => {
    report(err);
    process.exit(1);
  },
);
