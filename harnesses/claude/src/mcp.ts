// The project's MCP servers, offered to the agent (IMM-2676, part of IMM-2672).
//
// The pod never holds a URL or a token. For each name in HUDDLE_MCP_SERVERS
// the harness registers one in-process SDK MCP server, named after it, whose
// tools/list and tools/call go over the hub stream as FromHarness.mcp_list_tools
// and mcp_call_tool; the API holds the credential and calls the remote server
// (server/mcpproxy.go, docs/harness-contract.md). Schemas and results travel
// as the remote server sent them: the in-process server answers tools/list
// with the remote inputSchema untouched (a zod shape would rewrite it), and
// passes a call's content and structuredContent back as given.
//
// Like the dispatch broker, the MCP broker owns the pending requests. A
// request ends exactly once: by the server's answer, by its own abort (which
// sends mcp_cancel; the server then sends no answer), by a timeout a little
// over the server's call deadline (so a lost reply cannot hang the call), or
// by failAll when the run ends. A hub stream ending does NOT end a request:
// the server answers on the current stream.
//
// Nothing here runs unless HUDDLE_MCP_SERVERS names a server and the session
// is attended and holds its calls for a person (see Runner.mcpServers).

import { randomUUID } from 'node:crypto';
import { McpServer } from '@modelcontextprotocol/sdk/server/mcp.js';
import { CallToolRequestSchema, ListToolsRequestSchema } from '@modelcontextprotocol/sdk/types.js';
import type { McpSdkServerConfigWithInstance } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import {
  McpCallToolSchema,
  McpErrorKind,
  McpListToolsSchema,
  type McpTier,
  type McpCallTool,
  type McpCallToolResult,
  type McpListTools,
  type McpListToolsResult,
} from './gen/huddle/harness/v1/harness_pb.js';
import { DISPATCH_SERVER } from './dispatch.js';
import { GOAL_SERVER } from './goal.js';

/** The launch variable naming the project's MCP servers: comma separated names, never a URL or token. */
export const MCP_SERVERS_ENV = 'HUDDLE_MCP_SERVERS';

/**
 * The launch variable carrying the tools the project selected per server
 * (IMM-2870): a JSON object of server name to tool names, only for a server
 * the project restricted. A server with no entry offers every tool.
 */
export const MCP_TOOLS_ENV = 'HUDDLE_MCP_TOOLS';

/** The most characters in a server name (server/mcpproxy.go's name rule). */
export const MCP_NAME_MAX = 20;
/** A server name: lowercase, digits and single underscores, never two in a row, so `__` always ends the name in mcp__<name>__<tool>. */
const MCP_NAME_RE = /^[a-z]([a-z0-9]|_[a-z0-9])*$/;

/**
 * How long one proxied request may stay pending before it fails with
 * MCP_TIMEOUT_REASON. The server bounds a list or a call at 60s
 * (mcpclient.Options.CallTimeout, dial and queueing included), so this is a
 * little over that: the server's own timeout answer arrives first, and this
 * only catches a reply that was lost.
 */
export const MCP_CALL_TIMEOUT_MS = 75_000;

/** The CLI's per-server tool timeout (McpSdkServerConfig.timeout): past the broker's, so the broker's words win. */
const MCP_SDK_TIMEOUT_MS = MCP_CALL_TIMEOUT_MS + 5_000;

const MCP_SERVER_VERSION = '1.0.0';

/** Whether name is a server name the API would accept, and not the harness's own `huddle` server. */
export function validMcpName(name: string): boolean {
  return name.length <= MCP_NAME_MAX && MCP_NAME_RE.test(name) && name !== DISPATCH_SERVER && name !== GOAL_SERVER;
}

/**
 * The server names of HUDDLE_MCP_SERVERS: trimmed, valid, distinct, in
 * order. An invalid name is skipped and reported by name only, never failing
 * the launch. Unset or empty is none.
 */
export function parseMcpServers(raw: string | undefined, onSkip?: (name: string) => void): string[] {
  const out: string[] = [];
  for (const part of (raw ?? '').split(',')) {
    const name = part.trim();
    if (name === '') continue;
    if (!validMcpName(name)) {
      onSkip?.(name.slice(0, 40));
      continue;
    }
    if (!out.includes(name)) out.push(name);
  }
  return out;
}

/**
 * The per-server tool selections of HUDDLE_MCP_TOOLS: a valid server name
 * mapped to its tool names, distinct and in order. Anything malformed is
 * skipped and reported (onSkip, a server name or "" for the whole value) and
 * leaves that server unrestricted here; the API's proxy applies the stored
 * selection on every list and call regardless, so nothing unselected can run.
 * An entry with no tool names is skipped: a selection is never empty.
 */
export function parseMcpToolSelections(raw: string | undefined, onSkip?: (name: string) => void): Map<string, string[]> {
  const out = new Map<string, string[]>();
  if (raw === undefined || raw === '') return out;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    onSkip?.('');
    return out;
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    onSkip?.('');
    return out;
  }
  for (const [name, tools] of Object.entries(parsed)) {
    if (!validMcpName(name) || !Array.isArray(tools)) {
      onSkip?.(name.slice(0, 40));
      continue;
    }
    const names: string[] = [];
    for (const t of tools) if (typeof t === 'string' && t !== '' && !names.includes(t)) names.push(t);
    if (names.length === 0) {
      onSkip?.(name.slice(0, 40));
      continue;
    }
    out.set(name, names);
  }
  return out;
}

/**
 * The server a tool name belongs to when it is a name an MCP server's tool
 * would have, mcp__<server>__<tool>; undefined for any other name. A server
 * name never holds `__`, so the first one ends it.
 */
export function mcpServerOf(toolName: unknown): string | undefined {
  if (typeof toolName !== 'string' || !toolName.startsWith('mcp__')) return undefined;
  const rest = toolName.slice('mcp__'.length);
  const end = rest.indexOf('__');
  if (end <= 0 || end + 2 >= rest.length) return undefined;
  return rest.slice(0, end);
}

/**
 * The tool part of an mcp__<server>__<tool> name; undefined for any other
 * name. The server never holds `__`, the tool may.
 */
export function mcpToolOf(toolName: unknown): string | undefined {
  if (mcpServerOf(toolName) === undefined) return undefined;
  const rest = (toolName as string).slice('mcp__'.length);
  return rest.slice(rest.indexOf('__') + 2);
}

export const MCP_LOST_REASON = 'this session ended before the MCP server answered';
export const MCP_UNREACHABLE_REASON = 'Huddle could not be reached to call the MCP server; try again later';
export const MCP_CANCELLED_REASON = 'the MCP request was cancelled';
export const MCP_TIMEOUT_REASON = 'the MCP server did not answer in time';
export const MCP_BAD_RESULT_REASON = 'Huddle answered with an MCP result that could not be read';

/** What the model is told for a call to a tool the project did not select (IMM-2870). */
export function mcpToolNotSelectedText(server: string, tool: string): string {
  return `the tool ${tool} of the ${server} server is not selected for this project's sessions; do not retry it`;
}

/** What the model is told for a failed request of one kind; undefined error text is the server's own. */
export function mcpErrorText(server: string, kind: McpErrorKind, serverText: string): string {
  switch (kind) {
    case McpErrorKind.NEEDS_AUTH:
      return `the ${server} server needs reconnecting in project settings`;
    case McpErrorKind.NOT_CONFIGURED:
      return `the ${server} server is not configured for this project, or is turned off`;
    case McpErrorKind.UNREACHABLE:
      return `the ${server} server could not be reached`;
    case McpErrorKind.TIMEOUT:
      return `the ${server} server did not answer in time`;
    case McpErrorKind.TOO_LARGE:
      return `the ${server} server answered with more than the size limit`;
    case McpErrorKind.CANCELLED:
      return MCP_CANCELLED_REASON;
    default:
      // INTERNAL and anything the harness does not know: the server's own words,
      // which it keeps free of credentials, else only the fact.
      return serverText !== '' ? serverText : `the ${server} server returned an error`;
  }
}

/** The tools of one server, each remote tool object as given. */
export type McpListOutcome = { ok: true; tools: McpToolObject[] } | { ok: false; kind: McpErrorKind; error: string };

/** A tool as the remote server described it; only the fields the harness reads are typed. */
export interface McpToolObject {
  name: string;
  description?: string;
  inputSchema?: unknown;
  [key: string]: unknown;
}

/** A proxied call: the remote result, or why there is none. */
export type McpCallOutcome =
  | { ok: true; content: unknown[]; isError: boolean; structuredContent?: unknown }
  | { ok: false; kind: McpErrorKind; error: string };

/** The hub's send side, late bound in main.ts. Each says whether the frame went out (false: no live stream). */
export interface McpSender {
  list: (req: McpListTools) => boolean;
  call: (req: McpCallTool) => boolean;
  cancel: (requestId: string) => boolean;
}

interface Pending {
  server: string;
  settleList?: (o: McpListOutcome) => void;
  settleCall?: (o: McpCallOutcome) => void;
  /** Ends the request with an error of this kind, whichever it is. */
  fail: (kind: McpErrorKind, error: string) => void;
}

/** One entry of a McpServers push (IMM-2773): a valid server name and its tier. */
export interface McpServerEntry {
  name: string;
  tier: McpTier;
}

export class McpBroker {
  private names: readonly string[];
  private tiers = new Map<string, McpTier>();
  /** Per live in-process server: drops its tools/list cache and tells the CLI (IMM-2775). */
  private readonly refreshers = new Map<string, () => void>();
  private readonly pending = new Map<string, Pending>();
  private readonly sender: McpSender;
  private readonly newId: () => string;
  private readonly timeoutMs: number;
  private readonly log: (msg: string) => void;
  /** The tools the project selected, by server (IMM-2870); a server not in it offers every tool. */
  private selections: ReadonlyMap<string, readonly string[]>;

  /**
   * servers are the configured names (already valid, see parseMcpServers).
   * log gets one line per failure, never a credential: the server's texts
   * are fixed per kind. newId and timeoutMs are for tests.
   */
  constructor(
    servers: readonly string[],
    sender: McpSender,
    log: (msg: string) => void = () => undefined,
    newId: () => string = randomUUID,
    timeoutMs: number = MCP_CALL_TIMEOUT_MS,
    selections: ReadonlyMap<string, readonly string[]> = new Map(),
  ) {
    this.selections = selections;
    this.names = servers.filter(validMcpName);
    this.sender = sender;
    this.log = log;
    this.newId = newId;
    this.timeoutMs = timeoutMs;
  }

  /** The configured server names: the launch's, then each McpServers push replaces them (IMM-2773). */
  get servers(): readonly string[] {
    return this.names;
  }

  /** The tier a server came from by a push, or undefined for a launch-configured one. */
  tierOf(server: string): McpTier | undefined {
    return this.tiers.get(server);
  }

  /**
   * Replace the configured servers with entries (IMM-2773): invalid names
   * and repeats are dropped, order kept. A pending request of a removed
   * server is withdrawn from the API and ends NOT_CONFIGURED, so a removed
   * server is never callable. Returns the names added and removed.
   */
  setServers(entries: readonly McpServerEntry[]): { added: string[]; removed: string[] } {
    const next: string[] = [];
    const tiers = new Map<string, McpTier>();
    for (const e of entries) {
      if (!validMcpName(e.name) || next.includes(e.name)) continue;
      next.push(e.name);
      tiers.set(e.name, e.tier);
    }
    const added = next.filter((n) => !this.names.includes(n));
    const removed = this.names.filter((n) => !next.includes(n));
    this.names = next;
    this.tiers = tiers;
    for (const [id, p] of [...this.pending]) {
      if (!removed.includes(p.server)) continue;
      this.pending.delete(id);
      this.cancelRequest(id);
      p.fail(McpErrorKind.NOT_CONFIGURED, mcpErrorText(p.server, McpErrorKind.NOT_CONFIGURED, ''));
    }
    return { added, removed };
  }

  /** Register the refresh of the in-process server for name (the latest one wins). */
  onRefresh(name: string, refresh: () => void): void {
    this.refreshers.set(name, refresh);
  }

  /**
   * A push changed the servers (IMM-2775): every live server drops its cached
   * tools/list and sends one tools/list_changed, so the CLI lists again and
   * the model sees the new tools. A server with no live instance yet (it was
   * just added) has nothing cached and is skipped, as is one not configured now. Returns how many were told.
   */
  refreshTools(): number {
    let n = 0;
    // A removed name keeps its refresher: a remove then re-add before the query
    // applies it leaves the query on the same instance, which must still hear pushes.
    for (const [name, refresh] of [...this.refreshers]) {
      if (!this.has(name)) continue;
      refresh();
      n++;
    }
    return n;
  }

  /** Whether this launch configured the server. */
  has(server: string): boolean {
    return this.names.includes(server);
  }

  /** Whether toolName is a tool of a server this launch configured: mcp__<configured>__<tool>. */
  owns(toolName: unknown): boolean {
    const server = mcpServerOf(toolName);
    return server !== undefined && this.has(server);
  }

  /**
   * Whether the project's sessions load the tool of the server (IMM-2870):
   * true when the server has no selection, else only for a selected name.
   */
  toolSelected(server: string, tool: string): boolean {
    const sel = this.selections.get(server);
    return sel === undefined || sel.includes(tool);
  }

  /** The tools of a server's list the project selected, in the server's order. */
  selectTools(server: string, tools: McpToolObject[]): McpToolObject[] {
    const sel = this.selections.get(server);
    return sel === undefined ? tools : tools.filter((t) => sel.includes(t.name));
  }

  /** How many requests wait for an answer. */
  size(): number {
    return this.pending.size;
  }

  /** Ask for the server's tools. Never rejects. */
  listTools(server: string, signal?: AbortSignal): Promise<McpListOutcome> {
    return this.request<McpListOutcome>(
      server,
      signal,
      (id) => this.sender.list(create(McpListToolsSchema, { requestId: id, server })),
      (kind, error) => ({ ok: false, kind, error }),
      (entry, settle) => {
        entry.settleList = settle;
      },
    );
  }

  /** Call one tool of the server with arguments. Never rejects. */
  callTool(server: string, tool: string, args: unknown, signal?: AbortSignal): Promise<McpCallOutcome> {
    const argumentsJson = args === undefined || args === null ? '' : JSON.stringify(args);
    return this.request<McpCallOutcome>(
      server,
      signal,
      (id) => this.sender.call(create(McpCallToolSchema, { requestId: id, server, tool, argumentsJson })),
      (kind, error) => ({ ok: false, kind, error }),
      (entry, settle) => {
        entry.settleCall = settle;
      },
    );
  }

  private request<T extends McpListOutcome | McpCallOutcome>(
    server: string,
    signal: AbortSignal | undefined,
    send: (id: string) => boolean,
    failure: (kind: McpErrorKind, error: string) => T,
    bind: (entry: Pending, settle: (o: T) => void) => void,
  ): Promise<T> {
    if (!this.has(server)) return Promise.resolve(failure(McpErrorKind.NOT_CONFIGURED, mcpErrorText(server, McpErrorKind.NOT_CONFIGURED, '')));
    if (signal?.aborted) return Promise.resolve(failure(McpErrorKind.CANCELLED, MCP_CANCELLED_REASON));
    const requestId = this.newId();
    return new Promise<T>((resolve) => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      let onAbort: (() => void) | undefined;
      const settle = (o: T): void => {
        if (timer) clearTimeout(timer);
        if (onAbort) signal?.removeEventListener('abort', onAbort);
        resolve(o);
      };
      const entry: Pending = { server, fail: (kind, error) => settle(failure(kind, error)) };
      bind(entry, settle);
      // An abort withdraws the request and settles the call at once: the
      // server sends no answer to a cancelled request.
      onAbort = (): void => {
        if (this.pending.delete(requestId)) {
          this.cancelRequest(requestId);
          entry.fail(McpErrorKind.CANCELLED, MCP_CANCELLED_REASON);
        }
      };
      signal?.addEventListener('abort', onAbort, { once: true });
      this.pending.set(requestId, entry);
      // A reply that never comes ends the call, and the server is told to
      // drop the request in case it is still running.
      timer = setTimeout(() => {
        if (this.pending.delete(requestId)) {
          this.cancelRequest(requestId);
          entry.fail(McpErrorKind.TIMEOUT, MCP_TIMEOUT_REASON);
        }
      }, this.timeoutMs);
      let sent = false;
      try {
        sent = send(requestId);
      } catch {
        sent = false;
      }
      if (!sent && this.pending.delete(requestId)) entry.fail(McpErrorKind.UNREACHABLE, MCP_UNREACHABLE_REASON);
    });
  }

  /** Withdraw a request from the server; never throws. */
  private cancelRequest(requestId: string): void {
    try {
      this.sender.cancel(requestId);
    } catch {
      // best effort: the server's own deadline ends the remote call
    }
  }

  /** The server's answer to a list. An unknown id (answered twice, or already ended) is dropped, and false says so. */
  resolveList(r: McpListToolsResult): boolean {
    const p = this.pending.get(r.requestId);
    if (!p?.settleList) return false;
    this.pending.delete(r.requestId);
    if (r.error !== '' || r.errorKind !== McpErrorKind.UNSPECIFIED) {
      p.settleList({ ok: false, kind: r.errorKind, error: mcpErrorText(p.server, r.errorKind, r.error) });
      return true;
    }
    try {
      const tools: unknown = JSON.parse(r.toolsJson);
      if (!Array.isArray(tools)) throw new Error('not an array');
      p.settleList({ ok: true, tools: tools.filter((t): t is McpToolObject => typeof t === 'object' && t !== null && typeof (t as { name?: unknown }).name === 'string') });
    } catch {
      p.settleList({ ok: false, kind: McpErrorKind.INTERNAL, error: MCP_BAD_RESULT_REASON });
    }
    return true;
  }

  /** The server's answer to a call; see resolveList. */
  resolveCall(r: McpCallToolResult): boolean {
    const p = this.pending.get(r.requestId);
    if (!p?.settleCall) return false;
    this.pending.delete(r.requestId);
    if (r.error !== '' || r.errorKind !== McpErrorKind.UNSPECIFIED) {
      p.settleCall({ ok: false, kind: r.errorKind, error: mcpErrorText(p.server, r.errorKind, r.error) });
      return true;
    }
    try {
      const content: unknown = r.contentJson === '' ? [] : JSON.parse(r.contentJson);
      if (!Array.isArray(content)) throw new Error('not an array');
      const out: McpCallOutcome = { ok: true, content, isError: r.isError };
      if (r.structuredContentJson !== '') out.structuredContent = JSON.parse(r.structuredContentJson);
      p.settleCall(out);
    } catch {
      p.settleCall({ ok: false, kind: McpErrorKind.INTERNAL, error: MCP_BAD_RESULT_REASON });
    }
    return true;
  }

  /** The turn was interrupted: withdraw every pending request from the server and end each call. */
  cancelAll(): void {
    for (const [id, p] of [...this.pending]) {
      this.pending.delete(id);
      this.cancelRequest(id);
      p.fail(McpErrorKind.CANCELLED, MCP_CANCELLED_REASON);
    }
  }

  /** End every pending request: nothing can answer them any more. */
  failAll(): void {
    for (const [id, p] of [...this.pending]) {
      this.pending.delete(id);
      p.fail(McpErrorKind.INTERNAL, MCP_LOST_REASON);
    }
  }

  /** Log a failed list without any detail past the server's fixed words. */
  logListFailure(server: string, kind: McpErrorKind): void {
    this.log(`mcp: listing the tools of ${server} failed (${McpErrorKind[kind] ?? 'UNKNOWN'}); it has no tools this query`);
  }
}

/** The broker of a launch: its servers and the tools the project selected (IMM-2870). */
export function brokerFor(config: { mcpServers: readonly string[]; mcpToolSelections: ReadonlyMap<string, readonly string[]> }, sender: McpSender, log?: (msg: string) => void): McpBroker {
  return new McpBroker(config.mcpServers, sender, log, undefined, undefined, config.mcpToolSelections);
}

function signalOf(extra: unknown): AbortSignal | undefined {
  const s = (extra as { signal?: unknown } | undefined)?.signal;
  return s instanceof AbortSignal ? s : undefined;
}

/** A tool result for the model: the remote result as given, or an error text. */
export type McpToolResult = { content: Array<Record<string, unknown>>; isError?: true; structuredContent?: unknown };

/** The result of a call: the remote content, isError and structuredContent as given; a failure is an error result, never a throw. */
export function toolResultOf(outcome: McpCallOutcome): McpToolResult {
  if (!outcome.ok) return { content: [{ type: 'text', text: outcome.error }], isError: true };
  const res: McpToolResult = { content: outcome.content as Array<Record<string, unknown>> };
  if (outcome.isError) res.isError = true;
  if (outcome.structuredContent !== undefined) res.structuredContent = outcome.structuredContent;
  return res;
}

/**
 * The in-process MCP server for one configured name. tools/list asks the API
 * each time the CLI asks (a query start), and keeps the answer once it
 * succeeded until a push drops it (IMM-2775: it advertises listChanged and
 * sends tools/list_changed); a failure is logged, answered as no tools and retried at the
 * next query, so a list failure never fails the session. tools/call proxies
 * the call; the call's abort signal withdraws it.
 */
export function createMcpServer(broker: McpBroker, name: string): McpSdkServerConfigWithInstance {
  const server = new McpServer({ name, version: MCP_SERVER_VERSION }, { capabilities: { tools: { listChanged: true } } });
  let tools: McpToolObject[] | undefined;
  // Bumped by a refresh: a list that was in flight across it answers the old
  // set, so it must not become the cache.
  let generation = 0;
  server.server.setRequestHandler(ListToolsRequestSchema, async (_req, extra) => {
    if (!tools) {
      const gen = generation;
      const out = await broker.listTools(name, signalOf(extra));
      if (!out.ok) {
        broker.logListFailure(name, out.kind);
        return { tools: [] };
      }
      // Only the tools the project selected (IMM-2870), cut before the cache
      // so a cached list is never wider than the selection.
      const selected = broker.selectTools(name, out.tools);
      if (gen !== generation) return { tools: selected as never };
      tools = selected;
    }
    // The remote tool objects as given: name, description, inputSchema and
    // whatever else it sent (annotations, title), unchanged.
    return { tools: tools as never };
  });
  server.server.setRequestHandler(CallToolRequestSchema, async (req, extra) => {
    // A tool outside the selection is refused here, as an unknown tool is,
    // and nothing is sent to the API (IMM-2870).
    if (!broker.toolSelected(name, req.params.name)) {
      return toolResultOf({ ok: false, kind: McpErrorKind.NOT_CONFIGURED, error: mcpToolNotSelectedText(name, req.params.name) }) as never;
    }
    const outcome = await broker.callTool(name, req.params.name, req.params.arguments, signalOf(extra));
    return toolResultOf(outcome) as never;
  });
  broker.onRefresh(name, () => {
    generation++;
    tools = undefined;
    // Not connected yet (or already closed): the CLI will list on connect.
    server.server.sendToolListChanged().catch(() => undefined);
  });
  return { type: 'sdk', name, instance: server, timeout: MCP_SDK_TIMEOUT_MS };
}

/** One in-process server per configured name, keyed by name. */
export function createMcpServers(broker: McpBroker): Record<string, McpSdkServerConfigWithInstance> {
  const out: Record<string, McpSdkServerConfigWithInstance> = {};
  for (const name of broker.servers) out[name] = createMcpServer(broker, name);
  return out;
}
