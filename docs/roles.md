> This documents the role graph in `roles/roles.go`. `db` builds its
> enforcer from that package, and IMM-2285 will hand the same values to core
> as `app.Options.Roles` and `app.Options.Resources`. Edit both together:
> `TestRolesMatchDocs` in `roles/roles_test.go` fails until they agree. The
> test parses this file: keep each role as a `## Name (scope)` heading, an
> optional `Everything a X and a Y has` line (`an` before a vowel), and
> `- Resource: Verb` bullets. The resources and their extra verbs are in
> `Resources()` in `roles/roles.go`. Moved here from the Roles section of
> `docs/plan-high-level.md` (IMM-2284).

# Roles
Roles are cumulative where they inherit: a role has every permission of the roles it inherits, plus the ones listed under it. In Casbin each role inherits from those below it, so a permission is defined once.

Verbs are `Read`, `Create`, `Patch` and `Delete`, with exceptions that each apply to named resources only: `PermissionPrompts: Answer`; `Run`, which applies only to `Workflows: Run` and `HarnessLab: Run`; and `ReadOwn`, `CreateOwn` and `PatchOwn`, the own-object verbs (see Agent Client below).

`PermissionRules` (IMM-2417) are a project's always-allow rules. A Contributor reads and adds them (adding from project settings, `POST ./permission-rules`, needs `PermissionRules: Create` only; Always allow on a prompt also needs `PermissionPrompts: Answer`, because it answers the prompt, and a Contributor holds both), and a Project Manager deletes them, so a standing rule that applies to the whole project is removed by someone who manages it. A rule may name a whole tool with no pattern, for any tool except personal and Huddle Mail MCP tools (owner decision, 2026-11-30, IMM-2904), so adding one is the power to let every call to, say, `Bash` run unasked: that is why it is `PermissionRules: Create`, not a lighter right. Owner decision, 2026-11-18. Neither project token role holds any of it. A session's permission mode and a project's default mode (Ask, Auto-accept edits or Auto, IMM-2581, IMM-2579) are set with `PermissionPrompts: Answer`, which is all that going back to Ask (or making Ask the default) takes; turning Auto or Auto-accept edits **on**, or making either the default, also needs `PermissionRules: Create`, since both answer prompts for you. The default mode of a tier above the project (IMM-2928) is set with the tier's always-allow rule right, because turning Auto on for every project is that decision: `OrganizationPermissionRules: Create` for an organization's (an Organization Admin or Owner) and `InstallPermissionRules: Create` for the install's (the global Admin), every write including going back to inherit; a token holds neither. A Contributor holds both and may turn Auto on in a session they started (owner decision, 2026-11-22: no Project Manager gate on the role); in a collaborative session (IMM-2606, `docs/participants.md`) only the person who started it or a Project Manager may, so a participant who did not start it cannot; a project token holds neither, and a session a project token creates does not inherit the project's Auto default (IMM-2591). Auto has no deny list (IMM-2622) and resets to Ask when a session relaunches; see `docs/sessions.md`. Every change is audited (`project_audit_events`, kind `permission_mode`). See `docs/sessions.md`. Starting a workflow run in Auto or Auto-accept edits (IMM-3235) takes the same `PermissionRules: Create` in the project, on top of `Workflows: Run`, and is re-checked as each step session starts (a starter who lost it gets Ask for that step); a personal token may start a run in Ask only, and one that names no mode starts in Ask rather than inheriting the project's default, for its child runs too (IMM-3242), as a session a project token creates does. Allow all (IMM-2582) allows a session's pending prompts one by one through the plain answer route, so it needs `PermissionPrompts: Answer` and nothing more.

`AgentConversations: Patch` (IMM-2610) renames a session. A Contributor holds it, and the handler narrows it to the person who started the session or a holder of `AgentConversations: Delete` (a Project Manager and above). Neither fixed project token role holds it, but a Custom token can (see below). Audited as kind `conversation_title`.

`AgentConversations: Delete` (IMM-2449) deletes a session with its messages and events, singly or a project's queue in bulk. It is a Project Manager's, and so every role above one holds it: deleting removes a session's history for everyone in the project, where a Contributor's Stop keeps it. Neither fixed project token role holds it, but a Custom token can be given it (see below), and the global Admin, which reads no session, does not. The role definitions are reconciled into the policy on every start (`db.NewEnforcer`), so existing bindings in every organization get it without a migration.

Collaborative sessions (IMM-2606, `docs/participants.md`) add no role and no permission. Who may act in a session a person started is narrowed to its participants: the starter, a joined participant, or a caller who holds `AgentConversations: Delete` (a Project Manager and above, the "Project Manager" of the owner's rule) may send, answer, stop and invite; only the starter or such a caller turns Auto on or removes a participant. A session a project token started has no participants, and a project token is never one, so the role checks above apply to those alone.

No role can read secret values - this is intentional. Secrets can be written and deleted, but their values only ever reach agents. A project's secret names (not values), and the audit of who changed them, are readable with `Projects: Read`, so every member, a Contributor included, can tell the agent which variables exist (IMM-2461, ADR 0002 D6). Setting a new name needs `Secrets: Create`, replacing an existing one's value `Secrets: Patch` as well, and deleting `Secrets: Delete`. A Secrets Manager who is not also a member with `Projects: Read` can set and delete but not list. Neither project token role holds any of it.

A project's agent instructions (IMM-2566, see `docs/agent-instructions.md`) have no resource of their own: they are read with `Projects: Read` and replaced with `Projects: Patch`, the permission of every other project setting, so an Organization Manager and above edits them and every member reads them. A Project Manager does not hold `Projects: Patch`, so it cannot: the instructions steer an agent that holds the project's secrets and files, so they are changed by those who can change the project. Neither project token role holds either permission, so a token cannot change them (a test pins both).

An organization's agent instructions (IMM-2567) are read with `Organizations: Read` and replaced with `Organizations: Patch`, the permissions that read and rename the organization, so an Organization Admin and an Owner. No other role holds them and neither does a project token role. A project's text is layered after the organization's and cannot remove it.

`ProjectEgress` (ADR 0002 D6, IMM-2462) is a project's egress allow-list: the in-cluster namespaces and Services its harness pods may reach, and its internet egress toggle (IMM-2486: public addresses on TCP 80 and 443). Every member reads it (`ProjectEgress: Read`, a Contributor's), so everyone can see what the project's agent can reach. Only an Organization Admin (and so an Organization Owner) adds or removes a target (`Create`, `Delete`), and only they browse the cluster's discovered namespaces and Services for it (`GET /api/v1/projects/{projectID}/egress/discovered` needs `ProjectEgress: Create`), so the cluster's Service list is shown only to those who can act on it. The allow-list routes (IMM-2464) are `GET /api/v1/projects/{projectID}/egress` (Read), `POST` the same path (Create) and `DELETE .../egress/{entryID}` (Delete); the internet toggle's are `GET`, `POST` (turn on) and `DELETE` (turn off) on `/api/v1/projects/{projectID}/egress/internet`, under the same three verbs. A Project Manager, and an Organization Manager who inherits one, does not hold it: owner decision, 2026-11-19. The project's Kubernetes tab (IMM-2964, `GET /api/v1/projects/{projectID}/kubernetes`) is under `ProjectEgress: Read` too, so every member sees the project's ServiceAccount subject and the Kubernetes bindings that give it roles, and no one can change them there: access is a RoleBinding the namespace's owner merges by pull request, which Huddle never writes (`docs/harness-runtime-kubernetes.md`). Neither project token role nor the global Admin holds any of it.

`HarnessImages` (IMM-2482, epic IMM-2481) is the instance's catalog of harness images: name, description and a digest-pinned reference under the allowed registry path prefix (`HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX`), plus the builtin stock image, whose reference is the one the deploy sets. Only the global Admin holds it (Read, Create, Patch, Delete, under `/api/v1/admin/images`). The catalog is instance configuration, not any organization's or project's content, so it does not break the rule that the Admin reads no project: the Admin sees how many projects allow an image (the 409 on delete) and never which. `ProjectImages` is the catalog images a project allows and which is its default. Every member reads them (`Read`, a Contributor's), so the session picker can show them, and a Project Manager and every role above one allows an image (`Create`, which also lists the whole catalog for the picker, `GET .../images/catalog`), removes one (`Delete`) and sets the default (`Patch`). Owner decision, 2026-11-19. Neither project token role nor the global Admin holds `ProjectImages`; a project token's sessions run the project's default. See `docs/harness-images.md`.

`InstallProviders` (IMM-2727, epic IMM-2724) is the model providers the global Admin registers for the whole install, which every signed-in user's projects may then use. The same permissions cover the install-wide default provider and model (IMM-2728): `GET /api/v1/admin/provider-default` needs Read and `PUT` needs Patch, so only the Admin sets what a project with no default of its own falls back to. Only the global Admin holds it (Read, Create, Patch, Delete, under `/api/v1/admin/providers`, outside `/orgs/{orgID}`: the install organization that owns them is 404 on every organization route). `credential_ciphertext` is write-only on every one of those routes, as on an organization's, so the Admin still reads no organization's provider and no stored secret. A Provider Manager or Owner holds none of it: they manage only their own organization's providers (`Providers`). A member cannot reach these routes at all. No project token role holds it and it is not grantable to a custom token. One install credential serves every user, so usage is the operator's bill: set `concurrency_limit`, `allowed_models` and `run_cap_seconds` on every install provider, and until the tier-aware address check (IMM-2732) a cloud install must not register a private address there.

`ProjectMCPServers` (IMM-2673, epic IMM-2672) is the remote MCP servers a project registers for its sessions to use. Every member reads the list (`Read`, a Contributor's), so they can see which servers the project's sessions can reach and whether each is connected; the answer never carries a token, a client secret or any ciphertext, only whether a connection and a client secret exist. A Project Manager, and every role that inherits one, registers a server (`Create`), edits or enables it (`Patch`) and removes it (`Delete`). The routes are `GET` and `POST /api/v1/projects/{projectID}/mcp-servers` and `GET`, `PATCH` and `DELETE .../mcp-servers/{serverID}`. A connection is shared by the whole project: every member's sessions act as the person who connected it, so connecting is a manager's call, not a Contributor's. Each OAuth route uses one of these: Connect, the manual client (`PATCH .../oauth-client`) and the paste-back finish (`POST .../oauth/complete`) need `Patch`, Disconnect needs `Delete`, and the OAuth callback needs a session and re-checks `Patch` for the user who finishes the sign-in. Organization Manager, Organization Admin and Organization Owner hold these through Project Manager. Workflow Manager does not. Neither project token role, a custom token (it is not in the grantable list below: a token must not register servers or reconnect a third-party account) nor the global Admin holds it. Each change writes a project audit event of kind `mcp_server`.

`OrganizationMCPServers` and `InstallMCPServers` (IMM-2742, epic IMM-2724) are the remote MCP servers registered above the project: an organization's, which every project of the organization inherits, and the installation's, which every project of every organization inherits (the tiers are in docs/mcp-servers.md). Each has Read, Create, Patch and Delete. An Organization Admin (and so an Organization Owner) holds the first, under `/api/v1/orgs/{orgID}/mcp-servers`; only the global Admin holds the second, under `/api/v1/admin/mcp-servers`, and the install organization's own id reaches none of it (`/orgs/{orgID}` answers 404 for it). Patch includes connecting the server, and a connection is shared by everyone who can use the server: connecting an organization server makes every member's sessions act as the connecting person on that host, and connecting an install server does it for every user of the installation, so the Admin should connect a dedicated service account. A Project Manager holds neither, so a project cannot widen its own reach. Everyone who can use a server sees it, with its tier, in the project's effective list (`ProjectMCPServers: Read`, a Contributor's); no token or secret is ever returned. A Project Manager (`ProjectMCPServers: Patch`) may turn an inherited server off for its own project and back on (`PUT` and `DELETE` on `.../mcp-servers/{serverID}/override`, IMM-2745); that changes only the project's own choice, never the server.

`ProjectSkills`, `OrganizationSkills` and `InstallSkills` (IMM-2877, epic IMM-2875) are the skills (agentskills.io bundles, `docs/skills.md`) at the three tiers, each with Read, Create, Patch and Delete. Every project member reads the project's skills (`ProjectSkills: Read`, a Contributor's); a Project Manager, and every role that inherits one, uploads (`Create`), replaces the bundle of (`Patch`) and deletes them. An Organization Admin (and so an Owner) holds `OrganizationSkills` under `/api/v1/orgs/{orgID}/skills`; only the global Admin holds `InstallSkills`, under `/api/v1/admin/skills`. A skill's name and description come from its `SKILL.md`, so there is no separate rename permission or route: renaming is a re-upload (`Patch`). Skills put instructions and scripts in front of sessions, so no token of any kind can hold any of the three, and an upload is refused for a token even where the guard would let it through. Each change writes an audit event of kind `skill` (the project's, the organization's or the instance's own audit).

`ProjectProfiles`, `OrganizationProfiles` and `InstallProfiles` (IMM-2891, epic IMM-2889) are the named sub-agent profiles (a role such as `coder`, resolved to a provider, model, tool set and prompt) at the three tiers, granted exactly as the skills are: every member reads a project's (`ProjectProfiles: Read`), a Project Manager creates, replaces (`Patch`) and deletes them, an Organization Admin holds `OrganizationProfiles` under `/api/v1/orgs/{orgID}/profiles`, and only the global Admin holds `InstallProfiles`, under `/api/v1/admin/profiles`. A profile chooses the model and tools a sub-agent runs with, so no token of any kind can hold any of the three. Each change writes an audit event of kind `profile`.

`PermissionRules` (IMM-2417, IMM-2900) is a project's own always-allow rules; `OrganizationPermissionRules` and `InstallPermissionRules` (IMM-2906, epic IMM-2903) are the same rules set above it: an organization's, which every project of the organization inherits, and the installation's, which every project of every organization inherits. Each has Read, Create and Delete (a rule is never edited). An Organization Admin (and so an Owner) holds the first, under `/api/v1/orgs/{orgID}/permission-rules` (the install organization's own id is 404 there); only the global Admin holds the second, under `/api/v1/admin/permission-rules`. A Project Manager holds neither, so a project cannot widen its own reach, and no token of any kind can hold either: they are in no allow-list, and the handlers refuse a token even where the guard would let one through. A rule goes through the same gate as a project's (`validateAlwaysAllow`: any tool as a whole-tool rule, a Bash or WebFetch pattern the harness can enforce, never a personal `mcp__my_` or Huddle Mail tool), and an MCP rule must also name a server the tier can see: an organization rule one registered for the organization or the installation, an install rule one registered for the installation (the stricter reading, because a project may register its own server of any name). Deleting or re-pointing such a server drops the tier rules for its tools in the same transaction (an organization with a server of that name of its own keeps its rules when the install's goes). Every project member sees the project's effective list (`PermissionRules: Read`, a Contributor's), each rule with its tier and whether the project switched it off. A Project Manager switches an inherited rule off for its project, and back on, with `PUT` and `DELETE /api/v1/projects/{projectID}/permission-rules/{ruleID}/override`; that is `PermissionRules: Delete` (choice made in IMM-2906: switching a rule off removes an allowance for the project, as deleting a project rule does, so the same role; the MCP override uses `ProjectMCPServers: Patch` because that resource's Patch is what connects a server, a verb `PermissionRules` has no holder for). The project's own `DELETE .../permission-rules/{ruleID}` still removes only a project rule: an inherited rule's id there is 404, because the rule is not the project's to delete. Each change writes an audit event of kind `permission_rule` (the organization's or the instance's own audit for a tier rule, the project's for a switch, with the rule in its SDK form as subject). **Delivery (IMM-2907):** a session receives the effective list, so these rules are enforced, and a change at any tier reaches the running sessions it applies to at once (docs/sessions.md).

`InstallEgressGrants` (IMM-2914, epic IMM-2913) is the floor grants: letting one project reach one namespace or Service of the hard floor (`kube-system`, the old `huddle` namespaces, the registry and the rest of the grantable floor, `docs/adr/0002-per-project-egress-and-secrets.md` D1 and 3.2), which a project's own allow-list can never name. Read, Create and Delete, held by the global Admin alone, under `/api/v1/admin/egress/floor` (what can be granted) `/api/v1/admin/projects` (every project, for the Admin page's picker, IMM-2930) and `/api/v1/admin/projects/{targetProjectID}/egress-grants`. An Organization Admin, an Owner and a Project Manager hold nothing like it and cannot grant or remove a grant, and the project's own egress routes (`ProjectEgress`) refuse to add a floor namespace and to delete a grant, so a project cannot widen its own reach into the floor. No token of any kind can hold it, and the handlers refuse a token even where the guard would let one through. The core is never grantable, by anyone: every namespace starting `huddle-go`, every namespace starting `proj-`, `cilium-secrets` and `common-secrets`; the API refuses it (422, code `core`) and admission refuses it again. Each grant and each removal writes an audit event: kind `egress_grant` in the instance's audit and kind `egress` in the project's.

`InstallDirectory` (IMM-2931) is the Admin's read-only directory of organizations, projects and sessions and the people in each: Read only, held by the global Admin and by no organization role, project role or token (the handlers refuse a token too), under `/api/v1/admin/directory/`. It returns metadata only (names, counts, states, times, people and their roles) and never a transcript, message, event, file, prompt or secret, so it is not a way into any project's content. Every list is audited (instance audit, kind `directory`, action `list`). See `docs/organizations.md`, "The Admin page".

`OrganizationIntegrations` and `ProjectIntegrations` (IMM-2996, epic IMM-2989, ADR 0004) are the integrations framework's two resources. `OrganizationIntegrations` is what an organization installs and configures (GitHub, Slack, Google and the others): Read, Create, Patch and Delete, held by an Organization Admin and so an Organization Owner, because an integration holds the organization's credentials and reaches every project of it. `ProjectIntegrations` is a project's links to what the organization installed: every member reads it (`Read`, a Contributor's, as with `ProjectEgress`), and a Project Manager, with the Organization Manager, Admin and Owner who inherit one, links and unlinks (`Create`, `Delete`; there is no `Patch`). A Project Manager links only what the organization's admin installed, so cannot widen the project's reach, as `ProjectMCPServers` differs from `OrganizationMCPServers`. Neither is grantable to a token, and a user's own connections under `/api/v1/me/integrations` need no permission beyond being signed in. The routes that use these come with the stories that build them.

`InstallIntegrations` (IMM-3040, epic IMM-2989) is the install tier of an integration's config: the deployment-wide values of each kind that lists the `global` level (the GitHub App's id, keys and webhook secret), set from the Integrations page of the install admin instead of the environment, under `/api/v1/admin/integrations/`. Read and Patch, held by the global Admin alone and by no organization role, project role or token. Secrets are write-only: a read says only which are set.

There is no `OrganizationEmail` resource since IMM-3005 (ADR 0004 section 7.1): an organization's email backend (IMM-2753, epic IMM-2752) is checked as `OrganizationIntegrations: Read` and `Patch`, held by the same two roles, so nobody gained or lost access and the policy has 4 fewer p rules. The rest of this paragraph is what those two permissions mean for the backend: the backend is AWS SES or SMTP, the sender address, and the test send. `Read` shows the settings, never a secret (the answer says only whether a secret access key or a password is stored); `Patch` replaces them and sends the test message, which goes to the caller's own address only. An Organization Admin holds both, and an Organization Owner inherits them. A Project Manager, a Contributor, both project token roles, a custom token (an organization permission is never grantable to one) and the global Admin do not: the backend's credentials are the organization's, and the Admin reads no organization's content. The verbs are `Read` and `Patch` only; there is no `Update` verb in the vocabulary. The routes are `GET` and `PUT /api/v1/orgs/{orgID}/email` and `POST .../email/test`. See `docs/email.md`. A known coupling, by design (ADR 0004 section 7.1): any future role given `OrganizationIntegrations: Patch`, for example to delegate GitHub setup, can also change the email backend and its secret.

`InstallTokens` (IMM-2840, epic IMM-2836) is the install tokens the global Admin mints, lists and revokes under `/api/v1/admin/tokens`: API tokens that reach the install-wide operator reads and nothing else (never session or file content). Only the Admin holds it (Read, Create, Patch, Delete; the routes use Read, Create and Delete); an Organization Owner does not, and no token can, because it is not in the install allow-list.

`OrganizationLimits` (IMM-2849) is what bounds an organization, set by the global Admin alone under `PUT /api/v1/admin/organizations/{id}/project-limit`. Only `Patch` is granted, to the Admin; an Organization Owner does not hold it (an Owner holds `Organizations: Patch` in its own organization, which is how it renames it, and that is why the limit is not under that permission), and no token can, so an organization can never raise its own limit. See [organizations.md](organizations.md).

For owned vs project: project scope is Casbin domains, and "owned" is a matcher condition that the object's owner is the caller.

Roles form a graph, not a ladder. Some roles are narrow on purpose, so one responsibility can be delegated without granting everything above it. A user's permissions are the union of all their role bindings, so a Contributor who is also bound to Secrets Manager in the same project can manage that project's secrets. Inheritance:

```
Contributor  Secrets Manager
     \        /
   Project Manager
          |
 Organization Manager         Workflow Manager
          |
   Organization Admin   Provider Manager   Workflow Manager
            \               |               /
                Organization Owner

Admin (inherits nothing)
```

Admin inherits nothing: it operates the instance and reads no content (IMM-2254). It lists, under its own, only the permissions it holds globally. Organization Owner inherits Organization Admin, Provider Manager and Workflow Manager. There is no global Manager. Workflow Manager is an organization role: a global one would read every organization's workflows. An Owner holds it by inheritance. The workflow routes (IMM-2028, `docs/workflows.md`) are under `/api/v1/orgs/{orgID}/workflows`; `Workflows: Read` there is held also by the Organization Manager and Admin, which inherit it from Contributor, and `Create`, `Patch` and `Delete` by the Workflow Manager and Owner alone. The step routes (IMM-2029) are under `/api/v1/orgs/{orgID}/workflows/{workflowID}/steps` and hold `WorkflowSteps` in the same way: Read is also the Organization Manager's and Admin's, and Create, Patch and Delete are the Workflow Manager's and the Owner's alone. The link routes (IMM-2030) are under `.../workflows/{workflowID}/links`: reading them needs `WorkflowSteps: Read`, and creating or deleting a link needs `WorkflowLink: Create` or `Delete`, the Workflow Manager's and the Owner's alone. The step editor's Skill and Profile dropdowns (IMM-3107) read `GET /api/v1/orgs/{orgID}/workflow-step-options`, which needs `WorkflowSteps: Patch` (so the Workflow Manager and the Owner) and returns only names, `{skills:[{name}], profiles:[{name}]}`, the organization's and the install's together: no id, description, bundle, model or tool. The Workflow Manager still cannot read the organization's skill or profile lists (`OrganizationSkills: Read` and `OrganizationProfiles: Read` are the Organization Admin's and Owner's). The run routes (IMM-3034) are PROJECT routes under `/api/v1/projects/{projectID}/workflow-runs`: starting and cancelling need `Workflows: Run` in the project and listing and reading need `WorkflowRuns: Read` in the project (`docs/workflows.md`, *Runs*), held by the Contributor and every role that inherits it, which are the roles that read the project's agents. The organization-scoped Workflow Manager holds none of it: a run's inputs and outputs are the project's content, like its agents' messages, and `Workflows: Read` (which the Workflow Manager does hold, at organization scope) is deliberately not what these routes check. A personal token (IMM-3079) reaches the workflow routes above only when it holds the `manage_workflows` scope (organization routes) or `run_workflows` (project routes), and then it is decided as its user by exactly these permissions.

There are three scopes: global, organization and project. Every project belongs to exactly one organization. A global-scope binding applies in every organization and every project, but the global domain grants only through the Admin role: a stored global binding of any other role is ignored. An organization-scope binding applies in every project of the organization it names, and nowhere else. A project-scope binding applies only in the project it names. The authorizer checks the project's domain, then its organization's, then global, and any one granting is enough.

A role may be bound in its own scope or a wider one: a project role in a project or an organization, an organization role in an organization, a global role (only Admin) only globally. No role but Admin is bound globally. Binding a role needs `RoleBindings: Create` where the binding is made and every permission the role grants there, so nobody can grant a role wider than what they hold.

Two resources belong to organizations: `Organizations` (the organization itself: Read, Create, Patch, Delete) and `RoleBindings` (the role bindings made in an organization and its projects: Read, Create, Delete). Project tokens stay bound to one project and never draw on an organization binding; an organization token (IMM-2836) reaches only its own organization and its projects, by the scope test in `docs/project-tokens.md`, not by a binding. The API, the 409s and who can grant what are in `docs/organizations.md`.

## Contributor (project scope)
- Projects: Read
- AgentConversations: Read
- AgentConversations: Create
- AgentConversations: Patch
- AgentMessages: Read
- AgentMessages: Create
- AgentMessages: Patch
- PermissionPrompts: Answer
- PermissionRules: Read
- PermissionRules: Create
- Requests: Read
- Requests: Patch
- ProjectFiles: Read
- ProjectFiles: Create
- ProjectFiles: Patch
- ProjectFiles: Delete
- Workflows: Read
- Workflows: Run
- WorkflowRuns: Read
- WorkflowSteps: Read
- ProjectEgress: Read
- ProjectImages: Read
- ProjectMCPServers: Read
- ProjectSkills: Read
- ProjectProfiles: Read
- ProjectIntegrations: Read

## Secrets Manager (project scope)
A narrow role. Bind it on its own to delegate secret management for one project.
- Secrets: Create
- Secrets: Patch
- Secrets: Delete

## Project Manager (project scope)
Everything a Contributor and a Secrets Manager have, plus:
- UserInvitation: Create
- UserInvitation: Patch
- UserInvitation: Delete
- PermissionRules: Delete
- AgentConversations: Delete
- ProjectImages: Create
- ProjectImages: Patch
- ProjectImages: Delete
- ProjectMCPServers: Create
- ProjectMCPServers: Patch
- ProjectMCPServers: Delete
- ProjectSkills: Create
- ProjectSkills: Patch
- ProjectSkills: Delete
- ProjectProfiles: Create
- ProjectProfiles: Patch
- ProjectProfiles: Delete
- ProjectIntegrations: Create
- ProjectIntegrations: Delete

## Workflow Manager (organization scope)
A narrow role. Bind it on its own to delegate an organization's workflows. Running a workflow inside a project still needs `Workflows: Run` and `AgentMessages: Create` in that project, so this role does not give access to any project's agents.
- Workflows: Read
- Workflows: Create
- Workflows: Patch
- Workflows: Delete
- WorkflowSteps: Read
- WorkflowSteps: Create
- WorkflowSteps: Patch
- WorkflowSteps: Delete
- WorkflowLink: Create
- WorkflowLink: Delete

## Organization Manager (organization scope)
Everything a Project Manager has, in every project of the organization, plus:
- Projects: Create
- Projects: Patch
- Projects: Delete
- Providers: Read

## Organization Admin (organization scope)
Everything an Organization Manager has, plus the organization itself and its role bindings:
- Organizations: Read
- Organizations: Patch
- RoleBindings: Read
- RoleBindings: Create
- RoleBindings: Delete
- ProjectEgress: Create
- ProjectEgress: Delete
- OrganizationMCPServers: Read
- OrganizationMCPServers: Create
- OrganizationMCPServers: Patch
- OrganizationMCPServers: Delete
- OrganizationSkills: Read
- OrganizationSkills: Create
- OrganizationSkills: Patch
- OrganizationSkills: Delete
- OrganizationProfiles: Read
- OrganizationProfiles: Create
- OrganizationProfiles: Patch
- OrganizationProfiles: Delete
- OrganizationPermissionRules: Read
- OrganizationPermissionRules: Create
- OrganizationPermissionRules: Delete
- OrganizationIntegrations: Read
- OrganizationIntegrations: Create
- OrganizationIntegrations: Patch
- OrganizationIntegrations: Delete

## Provider Manager (organization scope)
A narrow role. Bind it on its own to delegate an organization's providers. It holds no `Projects: Read`, so it sees no project or session, and no `RoleBindings`, so it grants nothing. A Provider Manager can read the lab runs of everyone in its organization, which are scratch. `Providers: Read` and `Patch` also cover the organization's default provider and model (IMM-2730): `GET` and `PUT /api/v1/orgs/{orgID}/provider-default`. `Providers: Read` also covers `GET /api/v1/orgs/{orgID}/inherited-providers` (IMM-2731).
- Providers: Read
- Providers: Create
- Providers: Patch
- Providers: Delete
- HarnessLab: Run

## Organization Owner (organization scope)
Everything an Organization Admin, a Provider Manager and a Workflow Manager has, plus:
- Organizations: Delete

## Admin (global scope)
The operator. It lists and deletes organizations and users and sees who is in an organization, but reads no session, project, file, secret or organization provider, and creates no organization (any signed-in user does, which needs no permission). It inherits nothing. To help a member it is bound in that member's organization with whatever role is needed, and that binding is checked before `global`.
- Organizations: Read
- Organizations: Delete
- RoleBindings: Read
- Users: Read
- Users: Delete
- AccessReviews: Create
- ActivityCounts: Read
- HarnessImages: Read
- HarnessImages: Create
- HarnessImages: Patch
- HarnessImages: Delete
- InstallMCPServers: Read
- InstallMCPServers: Create
- InstallMCPServers: Patch
- InstallMCPServers: Delete
- InstallSkills: Read
- InstallSkills: Create
- InstallSkills: Patch
- InstallSkills: Delete
- InstallProfiles: Read
- InstallProfiles: Create
- InstallProfiles: Patch
- InstallProfiles: Delete
- InstallPermissionRules: Read
- InstallPermissionRules: Create
- InstallPermissionRules: Delete
- InstallDirectory: Read
- InstallIntegrations: Read
- InstallIntegrations: Patch
- InstallEgressGrants: Read
- InstallEgressGrants: Create
- InstallEgressGrants: Delete
- InstallProviders: Read
- InstallProviders: Create
- InstallProviders: Patch
- InstallProviders: Delete
- InstallTokens: Read
- InstallTokens: Create
- InstallTokens: Patch
- InstallTokens: Delete
- OrganizationLimits: Patch

## Agent Client (project scope)
The default role of a project token (IMM-2149), never a user. A project token is bound to exactly one project, so this role applies only there; an organization token may hold the same role, and then it applies in every project of its organization, and in no other. It is outside the graph above: it inherits nothing and nothing inherits it. It starts sessions and reaches only the ones it started: `ReadOwn` and `CreateOwn` are `Read` and `Create` limited to sessions whose creator is the caller, and apply only to `AgentConversations` (`ReadOwn`) and `AgentMessages` (both). `Requests` has `ReadOwn` and `PatchOwn` too (IMM-2024): a request is owned by whoever sent its message, so the request queue shows (and a later issue lets it change) only the requests the caller sent.
- AgentConversations: Create
- AgentConversations: ReadOwn
- AgentMessages: CreateOwn
- AgentMessages: ReadOwn
- Requests: ReadOwn
- Requests: PatchOwn

## Project Agent Client (project scope)
The wide project token role: every session of the token's project. Also outside the graph.
- AgentConversations: Create
- AgentConversations: Read
- AgentMessages: Create
- AgentMessages: Read

## Project Files Writer (project scope)
The import token role (IMM-2457): exactly what `cmd/huddle-import` calls, for a run that must not use a person's session. Also a project token role outside the graph, never bound to a user. `ProjectFiles: Read` is the listing that settles a 409, `Create` the mkdir and new files, `Patch` the `-overwrite` replace (`Patch` is destructive, not a safe write: the same verb lets the token move or rename entries with `overwrite=true`, which replaces the target, and `PUT` with `overwrite=true` and an empty body wipes a file. It can also read every file of the project and write any path, including `.git/hooks` and scripts an agent may later run, so treat the token as write access to the project's code. Mint it short-lived and revoke it after the import: see docs/project-tokens.md). It holds no `Projects: Read` on purpose: that permission also lists a project's secret names and audit, so the tool skips its project lookup under a token (the token is bound to one project). It holds no `Delete`, no sessions, secrets, egress, tokens or settings (and so cannot create or rename the project).
- ProjectFiles: Read
- ProjectFiles: Create
- ProjectFiles: Patch

**Custom tokens (IMM-2468).**
A project token (or an organization token, below) may instead be minted with a chosen set of permissions (role `Custom`, not a role in the graph above, so it has no `p` rules and nothing inherits it). The set is stored on the token's row and is limited to an allow-list: `AgentConversations` (Read, ReadOwn, Create, Patch, Delete), `AgentMessages` (Read, ReadOwn, Create, CreateOwn, Patch), `Requests` (Read, ReadOwn, Patch, PatchOwn) and `ProjectFiles` (Read, Create, Patch, Delete); Secrets, ProjectEgress, ProjectMCPServers, RoleBindings, Projects and every organization permission can never be given to a project token. The creator must hold each one in the project. An organization token's allow-list is that list plus `Projects: Read` and `Projects: Create` (only a Custom set may hold `Projects: Create`; no preset role does), and the creator must hold each in the organization. An install token has no role: it is always Custom, drawn from six reads (`Organizations`, `ActivityCounts`, `Users`, `InstallProviders`, `InstallMCPServers`, `HarnessImages`: Read), checked against what the Admin holds globally. No token of any kind can hold `Secrets`, `RoleBindings`, `ProjectEgress`, anything that manages tokens (`InstallTokens`, `Projects: Patch`, `Organizations: Patch`), `Organizations: Delete`, `Users: Delete` or `OrganizationLimits`. This is the one way a token can hold `AgentConversations: Delete` and a project-wide `Patch` on sessions, messages and requests, which no fixed role grants. See `docs/project-tokens.md` (the three kinds side by side) and `docs/design/token-permissions.md`.
