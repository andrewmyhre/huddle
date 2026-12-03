# Breaking changes

The client's breaking changes, newest first, each with a table from the old call to the new one. The server and its JSON were unchanged by both of the older ones (IMM-2204 and IMM-2198).

## Breaking change in IMM-2662 (client v0.4.0)

The client calls the `/sessions` endpoints and reads the session JSON names. No Go call changes; what changes is the wire, so a server that predates IMM-2661 (it has no `/sessions` paths) answers 404 to every call. Vendored copies take the new client together with a server that has IMM-2661.

The old paths keep working: the server still serves every `/api/v1/projects/{project}/conversations[...]` route, with its conversation JSON, until IMM-2666 removes them. **acme-app** vendors this client at `internal/third_party/huddleclient/client.go` and hardcodes `/conversations`; it keeps working unchanged until it re-vendors, and IMM-2666 waits for that. So there is no deadline on a vendored copy yet, but there will be: do not let the old copy outlive IMM-2666.

| before (client up to v0.3.0) | now (v0.4.0) |
|---|---|
| `POST`/`GET /api/v1/projects/{project}/conversations` | `POST`/`GET /api/v1/projects/{project}/sessions` |
| `.../conversations/{id}` and its `/messages`, `/events`, `/events/stream`, `/stop`, `/compact`, `/read` | `.../sessions/{id}` and the same suffixes |
| `{"conversation": {...}}` in a create, get or stop answer | `{"session": {...}}`; `SessionDetail.Session` is read from it |
| `{"conversations": [...]}` in a list answer | `{"sessions": [...]}` |
| an error path naming `{conversationID}` (a 422 for a bad id) | `{sessionID}` |

The server's own wording of an error (for example the 409 detail "the conversation has ended") is unchanged by this step; IMM-2664 renames it, so match on `APIError.Status` and not on that text.

Nothing else moves: `ListActivity` (`GET /api/v1/activity`) already decoded no conversation key, and the client has no call for the routes that gained session-named keys next to their old ones (`/requests`, `/session-invitations`, the permission-rules delete).


## Behaviour change in IMM-2254

The global Admin operates and no longer reads. No Go call changes; the answers do.

| before | now |
|---|---|
| a global Admin read every project, provider and lab run | it reads only where an organization binds it (Owner of each existing organization since migration 000030); `ListActivity` lists those organizations, and `GET /api/v1/activity/counts` gives counts for the others |
| a global Manager role | gone; a stored global binding of any role other than Admin grants nothing, and binding one is refused |
| a project that does not exist (or is in another organization than the request names) was 404 for a caller holding the permission globally, 403 for others | 403 for everyone, since no global role holds a project permission |
| `GET /api/v1/orgs` listed what the caller could read a project of | also lists every organization to the Admin (it holds `Organizations: Read` globally) |

## Removed route in IMM-2258

`POST /api/v1/projects` is gone. The client has no call for it, so no Go call changes; a script that posted to it uses `POST /api/v1/orgs/{orgID}/projects` instead (the organization's id or slug in the path; the body loses its `organization` field).

| before | now |
|---|---|
| `POST /api/v1/projects` with `{"slug", "name", "organization"}` | `POST /api/v1/orgs/{orgID}/projects` with `{"slug", "name"}` |
| a project with no `organization` went in the default organization | a new install has no default organization: create one first with `POST /api/v1/orgs` |

## Behaviour change in IMM-2251

`ListActivity` keeps its signature, and no call changes. What it returns does: the server lists only the sessions in projects where the caller holds `AgentConversations: Read` (globally, in the project's organization or in the project), where it listed every project's for a caller with that permission globally and refused everyone else.

| before | now |
|---|---|
| a caller without the permission globally got a 403 | a signed-in caller gets 200 with only the sessions it reads, an empty list when it reads none |
| a global reader got every project's sessions | unchanged at this step: a global binding that grants the read still lists every project |
| a project token got 403 | unchanged |

A client that treated a 403 as "no activity for me" now gets an empty list instead.

## Breaking change in IMM-2204

One `Provider` type now stands for a provider everywhere: in a listing, as a project's default, and on a request. The server and its JSON are unchanged.

| before | now |
|---|---|
| `SendMessageRequest{ProviderID: pr, Model: m}` | `SendMessageRequest{Provider: &client.Provider{ID: pr, Model: m}}`. `ID` still takes the id or the name |
| `SendMessageRequest{Model: m}` (model `m` on the default provider) | `SendMessageRequest{Provider: &client.Provider{Model: m}}` |
| `SendMessageRequest{}` (the project default) | unchanged: a nil `Provider` |
| `NewMessage().WithProvider(pr).WithModel(m)` | `NewMessage().WithProvider(&client.Provider{ID: pr, Model: m})`, or `WithProvider(listed.WithModel(m))` for a provider from `ListProjectProviders` |
| `Project.DefaultProvider` was a `*ProjectDefault{ProviderID *string, Model}` | a `*Provider`: `ID` and `Model`. A deleted provider is an empty `ID`, where it was a nil `ProviderID` |
| `ProjectProviders.DefaultProvider` was a `*UsableDefault{ProviderID, Model}` | a `*Provider`: `ID`, `Model`, and `Name` from the listed provider |
| `ProjectDefault`, `UsableDefault` | gone: `Provider` |
| `Session.ProviderID`, `Session.ProviderName`, `Session.Model` | `Session.Provider`: `ID`, `Name` and `Model`. A deleted provider is an empty `ID`, with `Name` and `Model` kept |
| `ActivitySession.ProviderName`, `ActivitySession.Model` | `ActivitySession.Provider`: `Name` and `Model` (the listing has no provider id) |
| a create answered without a prompt id came back as a response with an empty `PromptID` | `SendMessage` returns an error wrapping `ErrNoPromptID`, with the response, so `SessionID` still says which session the message reached |

On a request `Models` is ignored, so a listed provider can be passed as it is. A `Provider` with an empty `ID` and a `Name` sends the name, so it names that provider rather than falling back to the default. A `Provider` that sets none of `ID`, `Name` and `Model` is the same as no provider, so it is accepted with a `SessionID` too.

## Breaking change in IMM-2198

One `SendMessage` replaces the three ways there were to send a message, the client now says *session* where it said *conversation*, and its event and live-view types lose their `Lab` prefix. The server and its JSON are unchanged.

| before | now |
|---|---|
| `c.CreateConversation(ctx, p, client.CreateConversationRequest{ProviderID: pr, Model: m, Message: text, Title: t})` returning `*Conversation` | `c.SendMessage(ctx, p, client.SendMessageRequest{Provider: &client.Provider{ID: pr, Model: m}, Message: text, Title: t})` (`Provider` since IMM-2204): `resp.SessionID`, `resp.PromptID` (new: the first message's), `resp.Session` |
| `c.SendMessage(ctx, p, convID, text)` returning `*ConversationMessage` | `c.SendMessage(ctx, p, client.SendMessageRequest{SessionID: convID, Message: text})`: `resp.Message` is the stored message |
| `c.Send(ctx, p, convID, client.SendMessageRequest{Message: text, OutputSchema: s})` | `c.SendMessage(ctx, p, client.SendMessageRequest{SessionID: convID, Message: text, OutputSchema: s})` |
| polling `GetConversation` for a prompt's turn | `c.WaitForReply(ctx, p, sessionID, promptID)` |
| `GetConversation`, `ListConversations`, `StopConversation` | `GetSession`, `ListSessions`, `StopSession` |
| `Conversation`, `ConversationMessage`, `ConversationDetail` (`.Conversation`), `ConversationSummary` | `Session`, `SessionMessage`, `SessionDetail` (`.Session`), `SessionSummary` |
| `CreateConversationRequest` | gone: its fields are on `SendMessageRequest`, for a new session only |
| `LabEvent` (and its alias `Event`), `LabView`, `LabAgent`, `LabTask`, `LabTool` | `Event`, `View`, `Agent`, `Task`, `Tool` |
| `OutputSchema: map[string]any{...}` asked for the schema of `map[string]any` | it is the schema itself, encoded; use `WithOutputType(map[string]any{})` for the old meaning |

A new session's prompt id needs a server with IMM-2198; an older one answers no first message, and since IMM-2204 `SendMessage` then returns an error wrapping `ErrNoPromptID` (with the response, for its `SessionID`) rather than a `PromptID` nobody can wait on.

