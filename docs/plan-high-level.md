# High level

> Note (IMM-2199): this plan was written when sessions were called conversations, and keeps that word as a record. The current docs say session (`docs/sessions.md`).
This is a ground-up re-imagining of the Huddle app to move toward a platform.
- Users create projects and invite other users to collaborate on projects
- Agents run in ephemeral containers with data flow via gRPC
- Project conversations stream like Slack with new content appending to the bottom of the chat. 
- Agent messages, thoughts, actions, hooks are all conversation content types which can be filtered in/out of the conversation log (per-user setting)
- Fully RBAC-enabled API
- Projects have folders which are PVCs which are mounted to ephemeral agent containers
- Client library enabling other apps to run agentic processes (acme-app, automated processes)
- Workflows/pipelines which can be defined and customized in the web app and triggered via the API, enabling multiple trigger types (cron, hook, alert)

This re-imagining is no less ambitious than the existing effort. To minimize scope creep we will work methodically and intentionally to add capabilities. Starting with RBAC and OAuth baked in, then adding project management and finishing the new ephemeral container-based agent harness. The first milestone is being able to dialog with an agent within the context of a project and for it to be able to run tools, ask questions and raise prompts.
Next, inviting users to collaborate and uploading files into the conversation (rather than forcing the user to switch to a file browser).
Then a file browser, then workflows.

The concept of 'Personas' will not be carried in to this incarnation. A persona is a combination of an agent specialization with a voice. Voice is not going to be a first-class feature of this incarnation (none of the planned phases include it) and agent specializations are already better captured in the notion of 'skills' which are a well supported community standard.

This incarnation will strive to balance the UX optimally across Web and mobile devices. Unlike the previous incarnation, this one will need to support iPhones as well as Android because user #2 will be an iPhone user.

# Phases
Phases are numbered in roadmap order. They were renumbered on 2026-11-16 when the owner reordered the roadmap: phases 1 to 4e are unchanged, 5, 6 and 8 are new, and the old 5, 6 and 8 are now 9, 10 and 11.

## 1 - generic, undifferentiated web app with auth and RBAC
Verticals:
- User can login and see their avatar and name
- User can sign out
- User can click a Account link which opens a modal where account settings are visible. For now it just shows the user's avatar, name, email and role
- User can click a Close button to close the modal
- PR merges are automatically build and deployed to a development environment by a CI/CD system (Woodpecker)
- Users without a role binding are refused (generic 400x page)

Capabilities:
- RBAC with Casbin
- admin role with the owner's Google account ID configured as admin
- test users with other roles to verify gates work as expected (integration testing should be able to cover this?)
- OAuth (google)
- API (Golang), health check endpoint
- New UI in existing Huddle web layer (/v3) with a basic hello page
- User avatar, name is displayed on the page
- Avatar opens a menu with a Account link Sign Out link
- Side menu with 'Home' link
- support for project-scoped role-bindings, to enable "user can do X in project Y, but not in project Z"

API Endpoints:
- Health check (no-op for now - just return OK from API, meaning API is running)
- 'Can I' - test whether the caller can perform a specific action, modelled on Kubernetes `SelfSubjectAccessReview`. Any signed-in user can ask about themselves. Asking about another user is a separate endpoint (like `SubjectAccessReview`) gated by `AccessReviews: Create`, which only Admin holds.
- Endpoints required for OAuth
- Get current user avatar, name, email
- Sign out

## 2 - LLM Provider and Model management
Verticals:
- add/edit/delete LLM back-ends with support for major platforms - Anthropic (subscription, API key), OpenAI Compatible, LiteLLM, Ollama, DeepSeek
- select allowed models from each
- permitted concurrency level e.g: local models = 1 max, anthropic = unlimited / unset

Capabilities:
- Claude subscriptions are signed in through Claude Code's own login relay, never stored by Huddle, which Anthropic's terms may not permit a third-party app to offer, so users read them first (`docs/subscriptions.md`); there is no OAuth flow of our own
- support for base URL, API token

API Endpoints:
- List LLM Providers (Permissions: Providers: Read)
- Add LLM Provider (Permissions: Providers: Create)
- Edit LLM Provider (Permissions: Providers: Patch)
- Delete LLM Provider (Permissions: Providers: Delete)

## 3 - create a project
Verticals:
- User can create, edit and delete their projects

Capabilities:
- A database which contains projects
- A project structure with:
    - ID
    - SLUG
    - Name
    - Folder*
    - Allowed Providers and Models (All Providers and All Models are valid options)

API Endpoints:
- Projects CRUD

* Folders are per-project objects. I want to move away from the model of mounting the entire project folder to huddle as a hostPath, or any volumes as hostPath. I want to use proper abstractions. Kubernetes PVCs are are the abstraction IMO. I am fine with starting my projects fresh and migrating old data into new volumes. An 'Import' feature could be in scope depending on feasibility, but this is not a priority if I can import files by hand.
** Project folders are two volumes: files, and sessions. 

### 4 - conversations using the new agent harness
Phase 4 is split into five sub-phases. Each one ships on its own, and each extends the gRPC protocol rather than redesigning it.

Until 4c lands, agents start with every tool denied except a read-only allowlist (reading, tool and skill discovery, findings, sub-agents and planning; IMM-2093). Deny-by-default applies to agents as well as to API routes.

### 4a - harness and protocol
Verticals:
- a test program sends one prompt to an agent container and prints the structured stream it gets back. No API, no UI.

Capabilities:
- a vendorable Golang library which creates an agent harness (runtime=Kubernetes pod for now) using the LLM provider configuration provided to it, mounts secrets, the project filesystem and the agent session filesystem, sends a prompt to the agent, and streams output from the agent as structured data objects which a consuming Golang app can handle (the Huddle Agent API being the first consumer)
- the harness sits behind a runtime-driver interface, so a local-process runtime can run the harness tests without a cluster
- the first `.proto` contract: a prompt in, agent messages and a turn-completed event out, over one bidirectional stream. The container dials out to the harness.
- agents run with every tool denied except the read-only allowlist

### 4b - multi-turn conversations through the API
Verticals:
- the user can have a multi-turn conversation with an agent in the context of a project, meaning the project's persistent folder is mounted to the agent's container
- containers launched for the same conversation share a session ID, so the agent remembers earlier turns

Capabilities:
- a Huddle Agent API which launches and manages the lifecycle of agent harnesses
- a vendorable Golang client library for issuing requests to the Huddle Agent API
- conversations and sessions are stored server-side
- each project has its own session volume, separate from its files, mounted to the harness. The SDK's session path is set via env vars (e.g: CLAUDE_CONFIG_DIR for Claude Code, to be verified)

API Endpoints:
- create conversation (Permissions: AgentConversations: Create)
- list conversations (Permissions: AgentConversations: Read)
- send message (Permissions: AgentMessages: Create)
- stream conversation (Permissions: AgentMessages: Read)

### 4c - permission prompts
Verticals:
- when an agent requests a tool, a permission prompt appears in the conversation and can be answered by users with the required permission (answering prompts is a project-level role permission)
- an unanswered prompt is denied after a timeout, rather than leaving the agent waiting forever

Capabilities:
- the protocol carries a permission request from the agent and a decision back to it
- tools are no longer all denied: each tool call goes through the prompt, which denies by default

API Endpoints:
- answer permission prompt (Permissions: PermissionPrompts: Answer)

### 4d - content types and display settings
Verticals:
- messages, thoughts, tool usages and lifecycle hooks are all streamed via gRPC into the conversation log, and can be filtered in or out per the user's display settings
- server-persisted user settings

API Endpoints:
- read user settings (owner only)
- patch user settings (owner only)

### 4e - questions and the message queue
Verticals:
- questions from agents are presented in a carousel form (for multiple questions), with multiple choice answers, plus a field for a custom answer, and a None of these / discuss option
- questions are presented to all users simultaneously, and when answers are provided those events are also streamed to other users in the conversation in realtime
- messages are queued according to provider settings while turns are in process

API Endpoints:
- answer question (Permissions: AgentMessages: Create)

### 5 - Admin Activity dashboard
IMM-2152. The admin Activity dashboard: every live session grouped by organization and project, with a side panel and a full view. The listing API is in [docs/activity.md](activity.md).

### 6 - Self-service organizations
Any signed-in user creates organizations and owns them, providers belong to an organization, sign-up is open or invite-only, and the global Admin operates but does not read. The design is [docs/self-service-organizations.md](self-service-organizations.md); its epic is to be filed.

### 7 - request queue
Verticals:
- the user can view a page which displays queued and processing messages as cards, with Providers along one axis and the queue order on the other axis
- the user can send a request to the top of the queue (behind any in-process message)
- the user can send a request to the agent immediately, interrupting the current request which will be moved to the top of the pending stack
- the user can redirect a queued request to a different provider and/or model within the set of allowed providers and models for the relevant project

Capabilities:

API endpoints:
- send a pending request to the agent immediately (Permissions: Requests: Patch)
- send a pending request to the top of the pending stack ("Process next") (Permissions: Requests: Patch)
- send a pending request to a different provider/model (Permissions: Requests: Patch)
- list pending requests the user has visibility of (Permissions: Requests: Read)

A user may act on a request if they own it, or if their role in the request's project grants the permission. See Roles for how owned and project scope are modelled.

### 8 - Improve the Conversations page
IMM-2235. Improved the project Conversations page (`ProjectConversations.svelte`, removed in IMM-2554: the Sessions page replaced it). Scope lives on IMM-2235.

### 9 - files
(Phase 5 until 2026-11-16.)
Verticals:
- the user can click a paperclip icon to open a dialog to browse for files to upload
- file browser

Capabilities:
- replicate the current file browser capabilities
- chat attachments are uploaded to the server and appear in-situ as attachments in the conversation log
- initially the files are stored in a conventional path (e.g: `chat_attachments`) but context menus allow moving the files to another location in the project
- conversation log file context menu includes: Open (native on mobile devices), Open Folder (navigates to the folder in the file browser), Move (choose another location in the project for the file), Delete (deletes from the server and from the conversation log)
- project filesystems are shared with agents via PVCs which are mounted when the agent harness is launched
- project filesystems are shared with users via a sidecar which brokers access to the main project volume

### 10 - multi-user
(Phase 6 until 2026-11-16.)
Note (2026-11-16): phase 6, self-service organizations, now covers sign-up, invitations and organization ownership, so re-read this phase's scope against [docs/self-service-organizations.md](self-service-organizations.md) before it is refined.

Verticals:
- a user can invite another user to join a project
- the other user receives an invite link which allows them to log in and view the project(s) they have been invited to
- when inviting another user the new user's role can be selected. only roles with equivalent or lesser permissions are available for selection
- users share the main project conversation, so each message sent by a user to a project is queued for an agent to process

Capabilities:
- Within a project all users share the same conversation with the agent and therefore the same message queue
- Messages are attributed with the sender's name so the agent understands who is communicating with them and can respond accordingly
- This is not a chat app - user to user messages are not a planned feature, and all messages sent by users are sent to agents. There are no user messages an agent does not see.

### 11 - Workflows
(Phase 8 until 2026-11-16.)
Verticals:
- the user can create, edit and delete Workflows
- the user can create, edit and delete Workflow Steps
- the user can link Workflow Steps together

Capabilities:

API Endpoints:
- Workflow CRUD
- Workflow Step CRUD
- Workflow Step link create/destroy

# Roles
The role graph, the scopes and every role's permissions are in [`docs/roles.md`](roles.md), which `roles/roles.go` mirrors and `TestRolesMatchDocs` checks (IMM-2284). Edit them there.

# Glossary
## Provider
An LLM backend which the Huddle agent harness can issue requests to and stream responses back from using one of several supported protocols (e.g Anthropic, OpenAI, Ollama, LiteLLM, DeepSeek). Providers are managed on a global level by a user with specific role-based permissions.

## Organization
A group of projects above the project: every project belongs to exactly one organization. A role binding made in an organization applies in every project of it and nowhere else. Project slugs are unique within an organization, organization slugs across the instance. An instance starts with one, the default organization. See `docs/organizations.md`.

## Project
A project comprises a collection of files relating to a collection of tasks/epics/notes. Projects are the persistence layer that agents use to continue existing work, consume designs and other content provided by users or agents, and write their updates to. For pure software-engineering projects a source repository is sufficient, but for other use cases a source repository like Github creates unnecessary friction. For example, a user may have a 'Home Cooking' project and may just want to share recipes into the project folder. Backing such a file repository with Github, with commits, auth tokens etc is not needed and would be beyond the expertise of many people. Therefore projects are backed by regular filesystems, and Github repositories can be optionally configured for an agent to use within a project's configuration.

## Secrets
Key/value pairs which can be created at global- or project-scope. Global-scoped secrets can be read by any agent in any project, project-scope secrets can be read by agents working in that project only.

## Agent
An ephemeral agentic process that runs within a sandboxed container. The process is provided the configuration for a model provider backend, a filesystem mount and any secrets it may have access to. Lifecycle hooks are streamed from the agent via gRPC in order to facilitate question prompts, permission prompts and surface tool usages, thoughts and messages to the user.

## Persona
Retired. Voice support is no longer a priority and the agent specialization side is better implemented in Skills.

## Conversation
The project's log. It survives a session reset and links multiple sessions together under a single conversation ID.

## Session
The SDK's transcript. It fills up, gets compacted, and sometimes has to be replaced with a fresh one.

## Request
A package for transmission to an agent, including the sender, prompt and project for an agent to process.

## User
A human identity which interacts with the Huddle API. Humans are members of Projects, and each user membership has one or more Roles assocaited with it. The union of those roles determine what operations the user is allowed to perform.

## Role
A set of permissions granting an action, like creating a project or inviting a user.

## Skill
Skills are packaged, procedural knowledge in portable folders that agents can load on-demand. This is an open standard initially introduced by Anthropic. More information: https://agentskills.io/home

## Workflow
A workflow comprises one or more Workflow Steps, including an implicit End step. Workflows are globally-scoped but can be invoked in the context of a Project. Workflows can require input parameters. When a Workflow is started it invokes its initial Workflow Step via the Agent harness and awaits the results. The result determines which subsequent linked Workflow Step to invoke next. Workflows can branch between Workflow Steps (more explained in the following entry) but every branch must terminate with an End step. Workflows can be started via the API by a user with sufficient permissions or by an automated process.

## Workflow Step
An atomic step in a Workflow which sends a single prompt to an agent harness and awaits a response. The step receives the structured outputs of the previously finished steps in the workflow as context, not their full conversation logs, so a long workflow does not overflow the model's context window. Each step's full log is still kept and can be inspected, but is not passed on. A Workflow Step provides one or more answers as output, which enables the Workflow to branch. The agent is instructed to marshall its output into a structured JSON object which includes one or more answers, and is provided a JSON snippet with placeholders for each possible response. Each specific answer has a connector point which can be linked to the input of another Workflow Step, creating a network. Every WorkflowStep has an implicit 'Any' output node which is the fall-through if no other answers are selected by the agent.