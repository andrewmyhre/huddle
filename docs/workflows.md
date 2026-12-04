# Workflows

IMM-1997 epic; this page covers the first vertical, IMM-2028 (migration 000079): create, list, read, edit and delete workflows, and the second, IMM-2029 (migration 000081): the steps of a workflow (see *Steps* below). IMM-2030 (migration 000082) links the steps (see *Links* below). Nothing runs yet, and there are no triggers.

A workflow is a graph of steps that each send one prompt to an agent harness and branch on the structured answers (see *Workflow* and *Workflow Step* in `docs/plan-high-level.md`). A workflow is a name and a description, plus its steps.

## Owner: the organization

A workflow belongs to an **organization**. `docs/plan-high-level.md` says workflows are "globally-scoped but can be invoked in the context of a Project", and `docs/roles.md` (IMM-2254) re-scoped the Workflow Manager role from global to organization because a global one would read every organization's workflows. The roles table is what the code enforces and a test pins (`TestRolesMatchDocs`), so the routes follow it: workflows live under an organization, and a project runs its organization's workflows (the later run routes, `Workflows: Run` in the project). The plan's wording is out of date on this point.

## Routes

All under `/api/v1/orgs/{orgID}/workflows`. Each needs the permission in the organization (`server.InOrganization`); the install organization's id is 404.

| route | operation | permission |
|---|---|---|
| `GET` | `list-workflows` | `Workflows: Read` |
| `POST` | `create-workflow` (201) | `Workflows: Create` |
| `GET .../{workflowID}` | `get-workflow` | `Workflows: Read` |
| `PATCH .../{workflowID}` | `patch-workflow` | `Workflows: Patch` |
| `DELETE .../{workflowID}` (204) | `delete-workflow` | `Workflows: Delete` |

`PATCH` takes `name` and `description`, each kept when omitted; a null or empty `description` clears it, a null `name` is 422. A workflow of another organization is 404 on every route. No token of any kind holds a workflow permission and every handler refuses one.

## Who may do what

| role (bound in the organization) | read | create, patch, delete |
|---|---|---|
| Workflow Manager | yes | yes |
| Organization Owner (inherits Workflow Manager) | yes | yes |
| Organization Admin, Organization Manager (inherit Contributor) | yes | no |
| Provider Manager, global Admin | no | no |
| Contributor, Project Manager (bound in a project) | no | no |

A project-scoped Contributor holds `Workflows: Read` and `Run` for the later run routes, which are project routes. It does not reach these organization routes. `cmd/huddle-go/workflows_test.go` (`TestWorkflowRoutesPermissionMatrix`) pins this table against the real route table and role definitions.

## Validation

- `name`: trimmed, 1 to 100 characters (counted as characters, not bytes), unique in the organization ignoring case (409). A rename onto the workflow's own name in another case is fine.
- `description`: at most 2000 characters, empty allowed.
- The table repeats the limits as CHECKs and the unique index as `lower(name)`.

There is no audit event yet: `created_by`, `updated_by` and the timestamps are on the row. An audit kind needs a change to the three audit tables' kind CHECKs and can follow when steps land.

## UI

The organization page has a **Workflows** tab (`/orgs/{org}/workflows`) for everyone with `Workflows: Read` in the organization (`organizationAccess(me).canReadWorkflows`, mirroring the role table in `ui/src/lib/api/role-permissions.json`). The list (`OrgWorkflows.svelte`) shows each workflow as a link to its own page; Workflow Managers and Owners (`canManageWorkflows`) also get add, edit (name and description) and delete with a confirmation. The server decides: a 403, 409 or 422 is shown in the server's words. Targets are 44px and the layout is one column, so it works at 390px.

`/orgs/{org}/workflows/{workflowID}` shows the workflow and a `Steps` section (`data-slot="workflow-steps"`) that holds the step editor (below). IMM-2030 mounts the links there.

## Steps (IMM-2029)

A step sends one prompt to an agent harness and returns one of the answers it declares. A step belongs to a workflow (`ON DELETE CASCADE`), so it belongs to the organization through it. The table is `workflow_steps` (migration 000081: 000080 is the branch-reporting change's, so this one skips it; renumber at land time if `main` has moved): `name`, `prompt`, `skill_name`, `position`, and created and updated by and at; its answers are rows of `workflow_step_answers` (`id`, `step_id` with `ON DELETE CASCADE`, `label`, `position`).

### Routes

All under `/api/v1/orgs/{orgID}/workflows/{workflowID}/steps`, with the **`WorkflowSteps`** permission in the organization (the resource `docs/roles.md` already lists for the Workflow Manager). Who may do what is the same split as for workflows: Workflow Manager and Organization Owner hold every verb, the Organization Manager and Admin hold Read only, every token is refused. `cmd/huddle-go/workflows_test.go` (`TestWorkflowStepRoutesPermissionMatrix`) pins it against the real route table.

| route | operation | permission |
|---|---|---|
| `GET` | `list-workflow-steps`, in order | `WorkflowSteps: Read` |
| `POST` | `create-workflow-step` (201), appended last | `WorkflowSteps: Create` |
| `GET .../{stepID}` | `get-workflow-step` | `WorkflowSteps: Read` |
| `PATCH .../{stepID}` | `patch-workflow-step` | `WorkflowSteps: Patch` |
| `DELETE .../{stepID}` (204) | `delete-workflow-step` | `WorkflowSteps: Delete` |
| `PUT .../steps/layout` | `set-workflow-layout` (see *Graph editor API*) | `WorkflowSteps: Patch` |

`PATCH` takes `name`, `prompt`, `answers`, `skill` and `position`, each kept when omitted. `name`, `answers` and `position` may not be null (422); a null or empty `prompt` or `skill` clears it. `answers` is the whole new list (see *Answers have ids*). `position` moves the step to that place (0 is first) and the steps it passes shift by one; the move and the field changes are one transaction. A place outside `0 .. n-1` is 422. A delete renumbers the steps after it, so positions are always 0, 1, 2 with no gaps (the unique `(workflow_id, position)` constraint is `DEFERRABLE INITIALLY IMMEDIATE`, checked at the end of each statement, so a renumbering is one `UPDATE`). Two people appending at the same moment can take the same position: the loser gets 409 and tries again.

A step of another organization's workflow, or of another workflow of the same organization, is 404 on every route: every query names both the workflow and the organization (`db/query/workflow_steps.sql`), and `server/workflow_steps_db_test.go` calls each query directly with the wrong pair.

### Fields and validation

- `name`: trimmed, 1 to 100 characters, unique in the workflow ignoring case (409). Names are what a person picks when linking (IMM-2030).
- `prompt`: at most 20000 characters. Empty is allowed: a draft step. Whether an empty prompt may run is a run-time question for the later run issues.
- `answers`: the ordered answers the step may return, each `{id?, label, condition?}`. At most 20, each label trimmed, 1 to 50 characters, no two alike ignoring case (422). **`Any` is reserved** (ignoring case, 422).
- A NUL character in a name, prompt, answer or description (of a workflow too) is 422: Postgres text cannot hold it, and it would otherwise be a 500.
- `skill`: a skill name (lowercase letters, digits and single hyphens, at most 64, the agentskills.io rule in `skills.ValidateName`), or empty for none.

### The implicit Any output

Every step has an implicit `Any` output, the fall-through when the agent selects none of the declared answers (`docs/plan-high-level.md`, *Workflow Step*). It is **not stored**: storing it would be a row that can disagree with the rule. So the API never lists it in `answers` and refuses a declared answer named `Any` in any case, which would be a second output of the same name. The answers table's CHECK refuses it in any case as well. The UI shows `Any` as a dashed label after each step's declared answers. Any is the connector for the fall-through (see *Links*).

### Answers have ids

An answer is a row with a **stable id**, and the step returns `answers: [{id, label}]` in order. Links between steps (IMM-2030) will **key on the answer id**, not on the label: with a plain list of labels a rename could not be told from a delete plus an add, and a link would be lost. On create and on PATCH, `answers` is a list of `{id?, label, condition?}` (see *Graph editor API* for the condition):

- an entry **with** an id keeps that answer: its label and its place in the list may change, and the id stays. The id must be one of this step's answers (422 otherwise, also for an id listed twice or an id that was removed earlier);
- an entry **without** an id is a new answer with a fresh id;
- an answer of the step that the list leaves out is **removed** (its id is gone, and so will be any link from it);
- an empty list removes every answer, and leaving `answers` out keeps them all.

On create no id is accepted: a new step has no answers yet. It is all one transaction with the other fields. Labels may swap in one write: the unique `(step_id, lower(label))` index cannot be deferred, so the store first parks the step's labels (as their ids) and then sets the new ones.

### Concurrency

Every write of a workflow's step or answer positions (create, patch, delete) runs in a transaction that first takes the workflow's row lock (`SELECT ... FOR UPDATE`, `LockWorkflowForUpdate`) and reads the order inside it. So a move is computed from the order that nothing else can change before it commits: a delete or an append beside it waits its turn, positions stay `0..n-1`, and two appends at once both land. A PATCH reads the step first (outside the lock) for the fields it keeps and writes them back with the changed ones, so two people changing different fields at once is **last write wins** for the fields the later one did not send; the answers and the position are decided under the lock and are not part of that.

A create, patch or delete of a step also sets the workflow's `updated_at` and `updated_by`.

### The skill reference (decision, 2026-12-02, from IMM-2028)

A step stores its skill **by name**, not by id. The name is resolved when the workflow runs, against the running project's skill tiers: project, then organization, then install. No project is in context while a workflow is edited, so the server does not check that the skill exists (there is no foreign key), and the skill may be one a project adds later. The authoring picker therefore lists only the organization's and the install's skills, and **also takes any typed name**, with a hint that a project's own skills are looked up when the workflow runs. Skills hold the how; the workflow holds order, branching and inputs.

The picker lists what the person may read: the organization's skills need `OrganizationSkills: Read` (Organization Admin and Owner) and the install's need `InstallSkills: Read` (the global Admin). A Workflow Manager holds neither, so for them the list is empty and the typed name is the way in; a failed list is not an error in the editor.

### UI

`WorkflowSteps.svelte` fills the `Steps` section. Every reader sees the steps in order, each with its prompt, its skill, its declared answers and the implicit `Any`, each followed by where it goes (see *Links*). The `canManageWorkflows` roles also get Add a step, Edit, Move up, Move down and Delete with a confirmation. Move up and down are buttons, not drag handles, so they work from a phone and by keyboard. The form edits the name, the prompt, the answers (one field each, with Remove and Add an answer; blank rows are dropped before sending, and an answer being edited keeps its id so a rename is not a delete and an add) and the skill (an input with a datalist). Targets are 44px, one column, so it works at 390px. The server decides: a 403, 409 or 422 is shown in the server's words.

There is no audit event yet for steps either, as for workflows.

## Graph editor API (IMM-3037, story IMM-3033)

Two additions for the canvas editor (`IMM-3033`; migration 000099, renumber at land time). Nothing here changes how a workflow runs: putting the condition into the run-time prompt is the engine story's job.

### Answer condition

Each answer has an optional `condition`: the text telling the agent when to pick it. The column is `workflow_step_answers.condition text NOT NULL DEFAULT ''` (empty means none), at most **1000 characters** (counted as characters, after trimming; 422, and a CHECK in the table). A NUL character is 422. Every answer in every step response carries `condition` (a string, empty when none).

On create and PATCH an entry of `answers` is `{id?, label, condition?}`, and the condition follows the PATCH convention of the other optional fields:

- **omitted** (no `condition` key): an answer with an id **keeps** its stored condition (a rename or a move does not lose it); a new answer has none;
- **null or an empty string** (or only white space): **clears** it;
- **a string**: replaces it (trimmed).

The server tells omitted from null by `OmittableNullable` on `AnswerInput.Condition`. `SetWorkflowStepAnswers` replaces a condition only where the caller sent one (a parallel `set_conditions` array), so a client that does not know the field cannot erase it. The list editor (`WorkflowSteps.svelte`) has a condition field under each answer and always sends the condition it holds, so editing a step through it never loses one.

### Canvas position

`workflow_steps.canvas_x` and `canvas_y` are `double precision`, nullable, and **separate from `position`** (the order, which marks the first step). `null` means not placed: the editor lays the card out. A CHECK keeps the pair together (both null or both set) and each within **-100000 to 100000**. Real numbers, so a drag is not rounded. A new step is not placed. The step response has `canvas_x` and `canvas_y` (null when not placed).

`PUT /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/layout` (`set-workflow-layout`, `WorkflowSteps: Patch`, the permission of editing a step) takes `{steps: [{id, x, y}]}` and returns the workflow's steps in order. It is the cheap write of a drag, for one card or many:

- it sets only the two canvas columns: **no `updated_at` or `updated_by`** of the workflow or of the steps changes (a moved card is not a content edit), and the order is untouched, so it takes **no row lock** (the step PATCH, create and delete still do). A PATCH of a step leaves its place alone;
- 1 to 500 steps, each once, `x` and `y` within the bound (422);
- **all or nothing**: every id must be a step of this workflow of this organization, else 422 and nothing moves (the query names both, as every step query does, and the handler compares the rows changed with the list). A workflow of another organization is 404;
- a step left out of the list keeps its place. There is no way to un-place a step through the API yet; the editor never needs it.

`cmd/huddle-go/workflows_test.go` (`TestWorkflowStepRoutesPermissionMatrix`) pins the permission; `server/workflow_graph_db_test.go` pins the rest over Postgres.

## Links (IMM-2030)

A link joins one **output** of a step to the step that runs next, or to **End**. An output is a declared answer or the implicit `Any`. End is the implicit last step of every workflow, so it has no row. The table is `workflow_step_links` (migration 000082; 000080 is taken by the branch-reporting change and 000081 is the steps, so renumber at land time if `main` has moved): `workflow_id`, `from_step_id`, `answer_id` (NULL means Any), `to_step_id` (NULL means End), `created_by`, `created_at`.

### What the table enforces

- **One link per output**: a unique index on `(from_step_id, answer_id)` for answer links and another on `from_step_id` for the Any link (one unique constraint would treat the NULLs as distinct and allow two Any links).
- **Nothing crosses workflows**: both ends carry the link's own `workflow_id` through composite foreign keys, so a target in another workflow, or another organization, is refused by the database and not only by the handler. An answer link names an answer of the from step (a composite key on `(answer_id, from_step_id)`).
- **Cascade**: deleting a step removes the links from it and to it; deleting an answer removes the link of that answer; deleting the workflow removes all of them. `SET NULL` was refused for a deleted target: it would turn the target into End silently.

### Any, and what an unlinked output does

Owner decision (2026-12-02): **an unlinked output ends the run**, so any step can act as an End step. An answer with no link of its own follows the step's `Any` link; if `Any` is not linked either, that output ends the run, exactly like an explicit End link (a link with no `to_step_id`). An answer's own link overrides Any. `Any` need not be linked, and a one-step workflow with no links is complete. Nothing is a "dead end", so there is no such warning. The explicit End link stays, for saying so on purpose.

### Removing an answer that has a link (decision, 2026-12-02)

A step PATCH that leaves an answer out removes it, and with it **its link** (the cascade). The PATCH is not refused. That is consistent with the rule above: the removed answer's route is simply gone and nothing is left dangling, because an output with no link ends the run (or follows Any). Refusing with a 409 that names the linked answers was the other option; it would make editing an answer list painful while the graph is under construction. A **rename or a reorder** keeps the answer id and so the link. Pinned by `TestWorkflowLinksOverPostgres` (removal drops the link, a rename keeps it).

### Routes

Under `/api/v1/orgs/{orgID}/workflows/{workflowID}/links`. Writing a link needs `WorkflowLink` (the resource `docs/roles.md` already gives the Workflow Manager, and the Owner by inheritance). Reading the links needs `WorkflowSteps: Read`, because the roles table has no `WorkflowLink: Read` and a link is part of the workflow's steps. Every token is refused. `cmd/huddle-go/workflows_test.go` (`TestWorkflowLinkRoutesPermissionMatrix`) pins it.

| route | operation | permission |
|---|---|---|
| `GET` | `list-workflow-links`, with the warnings | `WorkflowSteps: Read` |
| `POST` | `create-workflow-link` (201) | `WorkflowLink: Create` |
| `DELETE .../{linkID}` (204) | `delete-workflow-link` | `WorkflowLink: Delete` |

`POST` takes `from_step_id`, `answer_id` (omit for Any) and `to_step_id` (omit for End). Creating a link for an output that already has one **replaces** it, in one transaction under the workflow's row lock, so changing a target is one request (no delete-then-create gap). A `from_step_id`, `answer_id` or `to_step_id` that is not of this workflow is 422; a workflow of another organization is 404. Every write also sets the workflow's `updated_at` and `updated_by`. Every query names both the workflow and the organization (`db/query/workflow_step_links.sql`), and `server/workflow_links_db_test.go` calls each with the wrong pair.

### Validation: advice, never a gate on writes

The issue's "a workflow whose branch does not reach End cannot be saved" was relaxed by the owner (2026-12-02) into two warnings that **never block a write**. A link write is never refused for them. The list route returns them with the links as `validation: {ok, warnings}`: `ok` is true when there is nothing to warn about and is advisory; `warnings` is the list. They are computed on every read, not stored, by `validateGraph` in `server/workflow_graph.go`.

| warning | meaning |
|---|---|
| `unreachable` | no path from the first step (position 0) reaches the step |
| `no_exit` | no path from the step reaches an output that ends the run: **a loop with no way out**, where every output of every step in a cycle points back into it (or leads into one) |
| `no_steps` | the workflow has no step, so nowhere to start |

An output "ends the run" when it has an explicit End link, or has no link of its own and Any is unlinked or Any is End. A cycle is fine as soon as one output leaves it, whether by an End link or by being unlinked: the review loop of the issue-flow example (a blocking-findings answer links back to the fix step, and Any is left unlinked or linked to End). The **loop cap** (for example 3 review rounds) is a run-time concern and is not built or checked here.

**The run step (a follow-up, not built here) must refuse a workflow that has a `no_exit` warning.** An `unreachable` step is only dead weight and does not stop a run.

### UI

Each output of each step in `WorkflowSteps.svelte` (every declared answer and `Any`) has a target picker: a native `select` listing the no-link choice (`Follows Any` for an answer, `Ends the run (no link)` for Any), each step of the workflow and `End`. It is a list, not a canvas graph. Changing it sets or clears the link (one request) and reloads the advice. A reader sees the same targets as text: an unlinked output reads `Ends the run`, and an unlinked answer whose Any is linked reads `<target> (follows Any)`. A line `Check this workflow: N warnings` (or `No warnings.`) summarises the advice, and each warning is shown as an amber warning, not an error, on its step. The pickers are 44px high and wrap at 390px.

## Canvas graph editor UI (IMM-3038, story IMM-3033)

The workflow page's Steps section (`WorkflowEditor.svelte`) opens on the graph canvas (`WorkflowCanvas.svelte`) for everyone, with a **Graph / List** toggle; the list editor (`WorkflowSteps.svelte`) stays as the path with no dragging, for keyboard and screen readers. No library: Svelte 5, SVG for links and Pointer Events, so mouse, pen and touch share one path. Geometry lives in `ui/src/lib/workflowCanvas.ts` (cards have a fixed layout, so node places are computed, never measured).

- **Card**: an input node on the left; a drag handle (only the handle starts a move, so text stays selectable); the name, edited inline (saved on change); a prompt preview; Edit prompt (a floating dialog, 20000 characters, with the skill name); Make first (PATCH `position: 0`; the first card shows `Start`); Delete (confirmed). Server warnings (`unreachable`, `no_exit`) show on the card they are about.
- **Outputs**: one node on the right per declared answer, a `+` above `Any` (adds an answer: label and condition), and `Any` last, which has no remove, label or condition. A tap on an output opens its dialog: label, condition, **Next step** (the non-drag link picker: no link, any step, End) and Remove answer. Unlinked outputs keep the existing meaning: an answer follows Any, an unlinked Any ends the run.
- **Links**: drag from an output to another card's input node (30px radius) or to the End node, which calls `POST links` (replacing that output's link). A drop on empty canvas does nothing. Tap a link, then Remove link.
- **View**: drag empty canvas to pan; zoom with the buttons, the wheel or a pinch; Fit. Unplaced steps (null `canvas_x`) are laid out in columns by distance from the first step; a placed step is never moved by it. Nothing is saved until a card is dragged: then the moved cards go in one `PUT steps/layout` after 400 ms of quiet. A refused layout (422) shows the server's words and refetches.
- **Readers** see the same canvas with pan, zoom and Fit and no other control; every write is the server's decision and its words are shown.
