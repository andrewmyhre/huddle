# Named sub-agent profiles

IMM-2889 epic; schema IMM-2890 (migration 000070), API IMM-2891 (audit kind, migration 000071), built-ins IMM-2893 (migration 000073).

A profile names a sub-agent role (`coder`, `reviewer`) and says which provider, model, tools and system prompt it runs with. A skill asks for a sub-agent by name and the server resolves the name. Profiles are managed at the install, organization and project tiers, as skills are (`docs/skills.md`): no personal tier, no versioning.

## Tiers and routes

| tier | routes | permission (Read, Create, Patch, Delete) | held by |
|---|---|---|---|
| project | `/api/v1/projects/{projectID}/profiles` | `ProjectProfiles` | every member reads; a Project Manager writes |
| organization | `/api/v1/orgs/{orgID}/profiles` | `OrganizationProfiles` | an Organization Admin |
| install | `/api/v1/admin/profiles` | `InstallProfiles` | the global Admin |

Each tier has list and create (`GET`, `POST`) and read, replace and delete one (`GET`, `PUT`, `DELETE .../{profileID}`). `PUT` replaces every editable field, so an omitted optional field is cleared. No token of any kind holds a profile permission.

A project resolves its profiles with `GET /api/v1/projects/{projectID}/effective-profiles`: its own, its organization's and the install's, one per name, the narrowest tier winning (project, then organization, then install), each entry showing its `tier`. A Project Manager switches an inherited profile off with `PUT .../effective-profiles/{profileID}/override` and back on with `DELETE`. A switched-off profile is listed with `switched_off: true` and still holds its name, so it does not uncover a wider tier's profile of the same name. The project's own profile cannot be switched off (delete it), and one hidden by a nearer tier is 404.

## Validation at save time

- `provider_id` and `model` are both set or both omitted (omitted means the dispatching session's own).
- The provider must be one the tier may use: a project profile, one its organization or the install owns and the project's `allowed_providers` lists; an organization profile, its own or an install provider; an install profile, an install provider (an organization's would be invisible to the others). Unknown and not-allowed providers get the same 422.
- The model must be allowed by the provider's `allowed_models` and, for a project profile, by the project's `allowed_providers` (`db.ProjectModelAllowed`, the rule dispatch uses). 422 otherwise. An organization or install profile is checked against the provider only, because the projects that inherit it differ; the allowance can also change after a save, so it is a check at save time and not a launch guarantee.
- `allowed_tools` names are the names an always-allow rule may take (`validateAlwaysAllow` with no pattern): a built-in tool's own name or an exact `mcp__<server>__<tool>`, not the question tool or the SDK sub-agent tools. No duplicates, at most 64. Omitted means the launch default; an empty list means no tools.
- A name is unique in its tier (409).

## Dispatch (IMM-2892)

`dispatch_agent` takes `profile: <name>` and the server resolves it here (`server/sessionprofile.go`). Details are in `docs/sessions.md` (*A profile per child*); the rules that belong to profiles:

- **Resolution** is `ListEffectiveProfiles` for the dispatching project: nearest tier, switched-off excluded. Unknown and switched-off names are refused with the available names.
- **Null fields** take the dispatch default: no provider and model means the parent's, no tools means the harness default, an empty prompt means the default prompt. An empty tool list means no tools.
- **Explicit fields win.** A dispatch that names `provider` and `model` overrides the profile's, as it overrides the parent's (IMM-2882), and `model` alone keeps the profile's provider. The override is still checked by `createPlan`, so a profile cannot be used to run a model the project forbids. The alternative, refusing the combination, would make "this role on that model for one task" need a profile edit.
- **Allowance is re-checked per dispatching project** (`db.ProjectModelAllowed` through `createPlan`), because an organization or install profile is validated at save time against its provider only. The refusal names the profile and tier. A profile whose provider was deleted is refused, not run on another provider.
- **Sub-agent tools.** `allowed_tools` cannot name `Task`, `Agent` or the question tool, and a profiled child is given no MCP server, so no `dispatch_agent`, and the server refuses a dispatch request from a profiled session. A coder or reviewer child is therefore a leaf by design.
- **Resume** reapplies what was resolved at dispatch (name, tier, tools, prompt in `session_profiles`; model and provider on the session row). It does not re-resolve. A child stored before migration 000074 resumes with the six coder tools and the default prompt.

Every change writes an audit event of kind `profile` (the profile's name as subject, `old -> new` for a rename, never the prompt).

## Pod resource limits (IMM-3094)

A profile may carry `memory_limit`, `memory_request` and `cpu_limit` (Kubernetes quantities; empty is unset), columns of `profiles` (migration 000108), so a `coder` profile can get more memory than the image's default. They are part of the `PUT` body, returned on every read (including the effective list), and checked with `runtime.Resources.Check` (422; see `docs/harness-images.md`, "Pod resources per image"). Precedence, per field: **a workflow step's value, then the profile's, then the image's (or the driver's default)**. A dispatched child and a workflow step session get the merge at launch (`resolveResources`); what the profile and step set is stored with the session in `session_resources`, so an interrupted session relaunched gets the same pod and does not re-resolve a later edit. The kube driver re-checks the merged values and refuses a launch that fails `Check`.

**The install ceiling.** A profile, like a step, can raise a field only up to what the global Admin allows (`docs/harness-images.md`, "The profile and step resource ceiling"): the larger of the launch image's value (the driver's default when the image sets none) and the install's ceiling for that field. Saving a value above it is a 422 that says the global Admin can raise the ceiling; a profile may always lower a field. Each layer is checked on its own at save (a request against its own limit, or against the most a limit may be when it sets none), and the **merged** pod is clamped and checked at every launch, so a profile request of 2Gi under a step limit of 1Gi launches with a 1Gi request.

## UI (IMM-2894)

A Profiles tab beside Skills: in project settings (the effective list with tier badges, a switch-off for inherited rows, add, edit and delete for a Project Manager), in the organization page (an Organization Admin) and on the Admin page (the install tier). The provider and model pickers offer only what the tier lists; allowed tools has three states in the form (launch default, only these tools, no tools). A 422 or 409 from the server is shown as worded.

## Built-in profiles

A fresh install ships two install-tier profiles, seeded by migration 000073 (IMM-2893):

| name | tools | prompt |
|---|---|---|
| `coder` | Read, Edit, Write, Bash, Grep, Glob | the prompt and tool set of the hardcoded launch profile of IMM-2883 (`CODER_SYSTEM_PROMPT` and `CODER_TOOLS` in `harnesses/claude/src/profile.ts`), copied verbatim |
| `reviewer` | Read, Grep, Glob, Bash (no Edit or Write tool) | a short review prompt that tells it not to change files (Bash can still write, so this is an instruction, and every Bash call goes through the permission rules); issue-flow's reviewer ran on the default profile, so there was nothing to port |

Both have `provider_id` and `model` NULL, so a sub-agent runs on the dispatching session's own provider and model (for flows, the local model) until an Admin (or a nearer-tier profile of the same name) pins one.

They are seeded by a migration and not at boot. The table has no built-in or read-only marker, so they are ordinary install-tier rows with `created_by` `system`: an Admin can edit them, and a deletion sticks (a boot-time seed would bring a deleted `coder` back on every restart). If an install already has an Admin-made install-tier `coder` or `reviewer`, the seed leaves it alone (`ON CONFLICT DO NOTHING`) and does not abort. The down migration deletes only these two rows, by id.

Since IMM-2892, `dispatch_agent` resolves `profile: "coder"` from these rows (see *Dispatch* above).
