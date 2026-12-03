# Huddle overview: what it is, how it works, and whether to use it

This page is for an engineer or agent on another project who is deciding between adopting Huddle and calling an OpenAI-compatible inference proxy such as llama-swap directly. It states what Huddle does, what it costs to run, and where calling the model yourself is the better choice. Every claim is taken from the code and docs of the repository; where something is not measured, the page says so.

## The short answer

- If you need **one completion from a model**, call llama-swap (or any inference server) directly. Huddle adds nothing you want, and it is a heavy way to get a completion.
- If you need an **agent**, meaning a model that runs tools over many turns in a working directory, with a history you can read back, permissions a person can grant, and several people or programs sharing it, Huddle is that platform. Building the same pieces on top of a bare inference endpoint is most of what Huddle is.
- Huddle does not replace llama-swap. It sits above it: llama-swap stays the model server, and Huddle is configured with it as a provider.

## What Huddle is

Huddle is a Go API plus a web app (a PWA) for running agent sessions. A **session** is one conversation with an agent, owned by a **project**. Each session runs its agent in a **harness**: a container (a Kubernetes pod) that runs the Claude Agent SDK, with the project's files mounted as its working directory. People use it from the web app, and programs use it through an HTTP API (OpenAPI 3.1, served at `/docs/openapi.json` on this site) or the Go client in this documentation set.

It is not an OpenAI-compatible endpoint. There is no chat-completions route: you send a message to a session and read events back.

## How it works

```
 browser / Go client / curl
          |  HTTPS, JSON, server-sent events
          v
   +-------------+      Postgres: users, roles, projects, sessions,
   |  Huddle API |----> messages, events, providers (credentials sealed)
   |  (Go, chi,  |      Redis: web sign-in state and sessions
   |  Huma)      |
   +------+------+      files broker: reads and writes project files
          | launches one pod per session run
          v
   +--------------+   gRPC stream: the pod dials out to the API's hub
   | harness pod  |<-------------------------------------------------+
   | Claude Agent |   prompts down; events, tool calls, permission   |
   | SDK, tools,  |   requests up                                    |
   | /workspace   |                                                   |
   +------+-------+                                                   |
          | Anthropic Messages protocol                               |
          v
   model provider: Anthropic, or llama-swap / LiteLLM / Ollama /
   DeepSeek / any OpenAI-compatible server configured as a provider
```

**API.** A Go HTTP server. Every route declares the permission it needs and the server refuses to start with a route that declares none. It stores everything in Postgres and decides access with Casbin roles (see Multi-user below).

**Sessions and history.** A message you send is stored, queued for the session and answered with a session id and a prompt id at once. The agent's work arrives as stored, ordered **events**: messages, thoughts, tool uses and results, permission prompts, questions, state changes. You can read them back (`ListEvents`), stream them live (server-sent events), or wait for one reply (`WaitForReply`). A session survives its pod: when the harness has stopped, the next message relaunches it on the same SDK session and the agent remembers the earlier turns. There is no turn cap and no overall time limit unless the provider sets a run cap (`run_cap_seconds`, off by default). A harness that is lost or stops responding is stopped by Huddle, and the session can resume.

**Harness pods.** Each launch is one pod, started by the API through the Kubernetes API, running as a non-root user with a read-only root filesystem, dropped capabilities and the default service-account token mount turned off. A project ServiceAccount token is still projected into the pod (one hour, rotated by the kubelet); Huddle grants that account no RBAC beyond the cluster's defaults, and it can reach the API server only if the operator has configured an egress rule for it. The project's files volume is mounted at `/workspace` and a separate sessions volume holds the SDK's own session state. The pod dials out to the API's hub over a bidirectional gRPC stream (a contract any SDK can implement; only the Claude Agent SDK harness ships today) and sends events up and receives prompts down. Heartbeats and an agent-state machine let Huddle say whether an agent is working, idle, waiting for a person, or lost.

**Providers.** A provider is a model backend configured per organization (or install-wide): an Anthropic API key, or an `openai_compatible` base URL such as llama-swap, LiteLLM, Ollama or DeepSeek. The harness speaks the Anthropic Messages protocol, so a provider must serve `/v1/messages`. llama-swap does, and Huddle's authors measured it against llama-swap with a Qwen model; Huddle sets one SDK option for such providers so chat templates that reject a late system message still work.

**MCP.** Remote MCP servers are registered per project, per organization, install-wide, or per person, and the agent sees their tools. The API proxies the calls and holds the credential, so a pod never has an MCP token or a server's address and a long session never sees an expired token.

**Files.** Each project has a folder of files that survives sessions. People browse and edit it in the web app, and attachments sent with a message are copied into the working directory. The API reaches the files through a separate broker service that confines every path to the project.

**Permissions and egress.** Tool calls are held for a decision. A person with the right role answers each prompt, or switches the session to Auto, or adds an "always allow" rule for the project. Each pod has its own NetworkPolicy: it reaches cluster DNS, the hub and its model provider, and nothing else unless a person allows it per project (an internet switch, an allow-list of in-cluster services, custom address ranges). Project secrets are given to the agent as environment variables by name and are write-only in the API.

## What Huddle adds over calling llama-swap directly

| need | calling llama-swap yourself | with Huddle |
|---|---|---|
| Conversation state | You keep and resend the message list, and trim it to fit context. | The server stores messages and events, resumes a session across pod restarts, and can compact one. |
| History and audit | You build storage and a viewer. | Every event is stored, ordered and queryable, with live streaming and a web view. |
| Tools | You write the tool loop, the sandbox and the tool set. | The Claude Agent SDK runs file, shell and search tools in a pod with the project's files mounted. |
| MCP servers | You wire each server and its credentials. | Registered once at project, organization, install or personal tier, proxied by the API. |
| Permissions | You build prompts and a way to answer them. | Held tool calls, Ask and Auto modes, project-wide always-allow rules, answered by people with the role. |
| Network control | Whatever your process can reach. | A NetworkPolicy per pod, widened per project by people with the role. |
| Concurrency on one GPU | llama-swap serializes or swaps models; how concurrent callers cope is up to them. | A per-provider `concurrency_limit` with a queue: waiting sessions hold no pod and little memory, and are run in order. |
| Several users | None. | Organizations, projects, roles, project tokens for programs, an Activity dashboard across sessions. |
| Typed results | Prompt and parse. | `OutputSchema` (JSON Schema) on a message, decoded in Go by `SendStructured[T]`. |
| Safe retries | Yours to build. | Idempotency keys on sends. |
| Observability | Whatever you log. | One structured log schema (API, RBAC decisions, agent events) shipped to Loki, a request id on every response, per-session state and a sub-agent tree in the UI. |
| Client | An HTTP client. | A Go client using only the standard library: send, wait, watch, structured replies, errors typed by cause. |

Provider slots deserve a note for llama-swap users. Local models often allow one request at a time. Huddle's provider `concurrency_limit` makes the agent side respect that: a session whose turn must wait for a slot is shown as queued and holds no pod while it waits, and a parent agent gives its slot back while it waits on a sub-agent so a limit of 1 does not deadlock.

## What it costs

- **A Kubernetes cluster.** The harness runtime is Kubernetes: the API creates pods, volume claims, per-pod NetworkPolicies and per-launch Secrets. A local-process runtime driver exists (the harness tests use it); it is not how Huddle is deployed. The cluster needs a storage class for per-project volumes (the project files volume is `ReadWriteMany`, mounted by both the agent pod and the files broker) and admission policies the repository ships.
- **Services to run.** The API, Postgres, Redis, a files broker, the UI, and a container registry for the harness image. Google sign-in is the web login, so you also need an OAuth client.
- **A pod per session run.** The default pod asks for 250m CPU and 512Mi of memory with limits of 2 CPU and 2Gi. There is no idle timeout: a pod stays until someone stops the session, the agent exits or fails, or the server restarts, and a later message then relaunches it. A single-reply session stops itself after its answer. Sessions waiting for a provider slot hold no pod.
- **Latency.** A turn that needs a new pod pays for scheduling, image start and the SDK starting before the first token. Huddle's documentation gives no measured figure for that, so measure it on your cluster. A turn on a warm pod pays only the SDK and the model.
- **Token overhead.** The Claude Agent SDK sends its own system prompt and tool definitions with its requests. That is prompt-processing work on a local model, and it grows with the tools and MCP servers you enable. The documentation does not measure its size, so measure it against your model. If you only want text in, text out, an unattended single-reply session (no tools, nobody to ask) is the lightest mode, but it still starts a pod.
- **Provider protocol.** The harness needs an Anthropic-compatible `/v1/messages` endpoint. Providers that only speak the OpenAI chat-completions protocol need a translating proxy such as LiteLLM in front.
- **One agent runtime today.** Only the Claude Agent SDK harness exists. The contract is SDK-neutral, but treat other SDKs as future work.
- **Access to the client.** The Go client is a package in a private repository, so adopting it means vendoring it or being granted access. The HTTP API is usable from any language.
- **Maturity.** The API reports version 0.1.0 and the system runs today as a small, single-operator install. Expect to read the code and to hit rough edges; there is no track record at scale.
- **Model quality.** The agent's tool calls are only as good as the model behind the Anthropic-protocol endpoint. A local model that handles plain chat well may still call tools poorly, and Huddle cannot fix that.
- **Operations.** You operate a stateful system: database migrations, volumes that must be backed up, pod admission policies, and a UI and API that deploy together.

## When to use which

Use **llama-swap directly** when:
- the work is one request in, one response out, or a loop you already own;
- you have no need for stored history, multiple users or permissioning;
- you have no cluster, or do not want one.

Use **Huddle** when:
- the agent runs tools against files and you want it sandboxed per project;
- a person must watch, approve or take over, possibly from a phone;
- several people or programs share the agent and need roles, history and an audit trail;
- several callers share a GPU and you want queueing and per-provider limits instead of collisions;
- you want to start agent work from another program and read a typed result (`SendStructured`), with retries that do not duplicate work.

Use **both**: Huddle with llama-swap as a provider is the intended local-model setup, so the choice is rarely either-or. What you adopt is the layer above the model server.

## Where to read next

- [Getting started with the Go client](../../client/docs/getting-started.md): install, tokens, a first message.
- [Client overview](../../client/README.md): the three calls most programs need.
- [Sending messages](../../client/docs/sending-messages.md) and [Waiting and watching](../../client/docs/waiting-and-watching.md): the session API in Go.
- [Session modes](../../client/docs/session-modes.md): single-reply, unattended, fresh turns.
- [What an agent inside a session sees](../../agentdocs/pages/llms.txt): the pages every harness carries about its own environment.
- [The OpenAPI spec](/docs/openapi.json): every route, with its schemas.
