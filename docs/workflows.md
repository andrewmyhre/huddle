# Workflows

IMM-1997 epic; this page covers the first vertical, IMM-2028 (migration 000079): create, list, read, edit and delete workflows, and the second, IMM-2029 (migration 000081): the steps of a workflow (see *Steps* below). IMM-2030 (migration 000082) links the steps (see *Links* below). IMM-3034 (migration 000101) adds declared inputs, the step profile and the run API (see *Inputs*, *Step profile* and *Runs* below). Nothing executes a step yet, and there are no triggers.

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

`PATCH` takes `name` and `description`, each kept when omitted; a null or empty `description` clears it, a null `name` is 422. A workflow of another organization is 404 on every route. No project, organization or install token holds a workflow permission and every handler refuses one. A personal token (IMM-3079, `docs/project-tokens.md`) is the exception: it is not a token to the handlers, so with the `manage_workflows` scope it reaches the organization workflow (including export and import), step, link and step-options routes, and with `run_workflows` the project workflow list and run routes. In both cases the user's own role decides each call, and a run it starts or cancels is the user's (`started_by` is the user's subject, not a token name).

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

The editor's Skill and Profile dropdowns read `GET /api/v1/orgs/{orgID}/workflow-step-options` (`list-workflow-step-options`, `WorkflowSteps: Patch`, IMM-3107): `{skills: [{name}], profiles: [{name}]}`, the organization's and the install's names together, sorted, each once, nothing else. It lets a Workflow Manager, who may not read the skill and profile lists, pick names instead of typing them.

| route | operation | permission |
|---|---|---|
| `GET` | `list-workflow-steps`, in order | `WorkflowSteps: Read` |
| `POST` | `create-workflow-step` (201), appended last | `WorkflowSteps: Create` |
| `GET .../{stepID}` | `get-workflow-step` | `WorkflowSteps: Read` |
| `PATCH .../{stepID}` | `patch-workflow-step` | `WorkflowSteps: Patch` |
| `DELETE .../{stepID}` (204) | `delete-workflow-step` | `WorkflowSteps: Delete` |
| `PUT .../steps/layout` | `set-workflow-layout` (see *Graph editor API*) | `WorkflowSteps: Patch` |
| `.../groups` | the visual groups (see *Step groups*) | `WorkflowSteps` verbs |

`PATCH` takes `name`, `prompt`, `answers`, `skill`, `position` and `group_id` (IMM-3170), each kept when omitted. `name`, `answers` and `position` may not be null (422); a null or empty `prompt` or `skill` clears it. `answers` is the whole new list (see *Answers have ids*). `position` moves the step to that place (0 is first) and the steps it passes shift by one; the move and the field changes are one transaction. A place outside `0 .. n-1` is 422. A delete renumbers the steps after it, so positions are always 0, 1, 2 with no gaps (the unique `(workflow_id, position)` constraint is `DEFERRABLE INITIALLY IMMEDIATE`, checked at the end of each statement, so a renumbering is one `UPDATE`). Two people appending at the same moment can take the same position: the loser gets 409 and tries again.

A step of another organization's workflow, or of another workflow of the same organization, is 404 on every route: every query names both the workflow and the organization (`db/query/workflow_steps.sql`), and `server/workflow_steps_db_test.go` calls each query directly with the wrong pair.

### Fields and validation

- `name`: trimmed, 1 to 100 characters, unique in the workflow ignoring case (409). Names are what a person picks when linking (IMM-2030).
- `prompt`: at most 20000 characters. Empty is allowed: a draft step. Whether an empty prompt may run is a run-time question for the later run issues.
- `answers`: the ordered answers the step may return, each `{id?, label, condition?}`. At most 20, each label trimmed, 1 to 50 characters, no two alike ignoring case (422). **`Any` is reserved** (ignoring case, 422).
- A NUL character in a name, prompt, answer or description (of a workflow too) is 422: Postgres text cannot hold it, and it would otherwise be a 500.
- `skill`: a skill name (lowercase letters, digits and single hyphens, at most 64, the agentskills.io rule in `skills.ValidateName`), or empty for none.

### Step kinds (IMM-3164)

Migration 000118 gives every step a `kind`: `prompt` (the default, and every step that existed), `join`, `sub_workflow`, `for_each` or `approval` (IMM-3179, below). The kind is chosen on create and is fixed: a PATCH that sends the step's own kind is accepted, any other is 422 (delete the step and add a new one). Only a prompt step has a prompt, skill, profile or pod limits; a join and a for-each step have no answers, only the implicit Any (422 on create, and on a PATCH that would leave answers). The table's `workflow_steps_kind_fields_check` holds the same split, so a handler bug cannot leave a join with a prompt.

| field | kinds | rule |
|---|---|---|
| `call_workflow_id` | `sub_workflow`, `for_each` | a workflow of the same organization (422 otherwise, checked on every write that sets it). It may be the step's own workflow or any other: **nothing refuses a recursive call** (ADR 0005 D14); the run-time depth cap of 5 and the tree caps are the brake. Deleting the called workflow sets it to null (`ON DELETE SET NULL`) instead of blocking the delete, and the step then has a `missing_workflow` warning. Send null on PATCH to clear it. |
| `input_map` | `sub_workflow`, `for_each` | the callee's input names mapped to templates: at most 20 entries, each key `[a-z][a-z0-9_]*` (at most 40), each value at most 2000 characters and a well-formed template (below). PATCH replaces the whole map. |
| `list_path` | `for_each` | a bare path, `steps.<step>.<path>`, no braces, at most 500 characters. Empty is a draft (`no_list_path`). |
| `concurrency` | `for_each` | 1 to 4, default 1. |

A template is text with `{{ ... }}` expressions: `{{name}}` (an input of the calling run), `{{steps.<step>.<path>}}` where `<step>` is the step's name as a slug (lowercase, every run of other characters becomes `_`: "Assess size" is `assess_size`) and `<path>` is dot-separated keys and array indexes into the step's stored `{answer, output}`, and in a for-each `{{item}}`, `{{item.<path>}}` and `{{item_index}}`. Save checks only that a template and a list path are **well formed** (422 otherwise) and, as warnings, that the step they name exists; a path into a step that declares output fields is also checked against them (*Declared step outputs*), and a path into a free output is not. The parser and resolver are pure functions in `server/workflow_templates.go` (`parseTemplate`, `templateRefs`, `parseListPath`, `renderTemplate`, `resolveListPath`) that the engine issues reuse: a string value is inserted as it is, a number, boolean, object or array as compact JSON, a missing path or null as the empty string, and a value is not expanded again.

The engine runs join steps and parallel links since IMM-3165 (see *Parallel branches*); sub-workflow steps run since IMM-3166 (see *Sub-workflow steps and child runs*) and for-each steps since IMM-3167 (see *For-each steps*). The editors draw and edit all of them (IMM-3169): see *Step kinds and parallel links in the editors*.

### Declared step outputs (IMM-3176)

Migration 000119 adds `workflow_steps.output_fields jsonb NOT NULL DEFAULT '[]'`: the structured output a **prompt** step declares (ADR 0005 section 4.5, D11). The step routes take it as `output_fields` on create and PATCH (PATCH replaces the whole list, omitted keeps it, null is 422, an empty list goes back to free output) and return it on every step; a non-prompt step with fields is 422, and a table CHECK holds the same. A run's snapshot carries it on the step (`output_fields`, absent for free output).

Each field is `{name, label, type, description, fields?}`:

| type | the reply holds | notes |
|---|---|---|
| `text` | a string | |
| `number` | a JSON number | |
| `yes_no` | `true` or `false` | |
| `text_list` | an array of strings | |
| `object_list` | an array of objects | `fields` declares each object's fields (type `text`, `number`, `yes_no` or `text_list`): one level, no list of objects inside one |

`name` is `[a-z][a-z0-9_]*`, at most 40 characters, unique in the step (or the object); `label` is 1 to 100 characters, `description` at most 500 (it is what the agent reads, the label when empty); at most 20 fields per step and per object; an object list needs at least one field; NUL is refused. All 422 with the field named.

**What the engine does** (`server/workflow_output_fields.go`):

- It builds the reply schema from the fields: `output` becomes a required object with one required property per field and no others, alongside `answer`. The prompt's closing section lists each field, its type and what it holds. A step with no fields keeps today's free, optional `output` object.
- It **validates the reply in Go** before storing it (the schema is a request, not a check): every declared field must be present with a value of its type. An empty string, an empty list and `false` are valid values, so a Ready answer with no children returns `[]`. A mismatch fails the step and the run naming the field, for example ``output field `leaves` item 3: `id` must be text``.
- Properties that were not declared, at the top of `output` and inside list objects, are **dropped** before the output is stored, which stays `{answer, output}`, so `steps.<step>.output.<field>` reads a declared field exactly as it reads a free one. Other keys of the reply are kept.

**Fields of one answer (IMM-3195).** A prompt step's field may carry `answer_id`, the id of one of the step's answers: the step's output is then one of several *outcomes*, and the agent picks exactly one. A field without `answer_id` is in every outcome; a field with one is in that answer's outcome only. Names stay unique across all outcomes and the 20-field cap counts them all. Rules (all 422):

- `answer_id` must be a uuid and one of the step's answers. A step being created has no answer ids yet, so set `answer_id` with a PATCH. An answer added in a PATCH has no id yet, so a field cannot name it until the next one.
- A PATCH that removes an answer removes that answer's fields, whether it sends `answers` alone or `answers` and `output_fields` together (the classic editor sends both and does not show `answer_id`, so it cannot leave them out itself). Only an `answer_id` that was never one of the step's answers is a 422. The server settles this again under the workflow's lock, so a field never outlives its answer: if another PATCH removes an answer between this PATCH's read of the step and the lock, a field naming it is dropped with it, whether this PATCH sent `output_fields` or not (IMM-3198). A PATCH that also sends `answers` keeping the removed answer's id (the classic editor's case, as it sends both) is still refused, as any `answers` entry naming an id the step no longer has is.
- The step's reply schema (below) repeats the shared fields in every outcome, so a declaration within the field caps can still be too big: create and PATCH build the schema as a run would and refuse one over the 64 KiB `output_schema` limit with a 422, and the YAML import route builds it the same way and refuses such a file with its 400 problem list (IMM-3198).
- Approval steps refuse `answer_id`: a person fills a gate's fields whatever they answer.

The engine reads the answer first (as for links), then validates only that outcome's fields: the shared ones and the chosen answer's own. A missing or mistyped one fails the step naming it; another outcome's fields are not required and, like any undeclared key, are dropped. Any (or an unknown label) is the shared fields only. A step with no `answer_id` anywhere keeps the plain schema above.

The reply schema keeps its root `{answer, output}` and puts the choice under `output`: an `anyOf` with one object per answer that has fields of its own (the shared fields plus its own, all required, no others), and one object with the shared fields only for Any and every answer without fields of its own, each described by the answers it is for. The harness hands the schema to the API as a tool's input schema, whose root may not be `oneOf`, `anyOf` or `allOf`, and `oneOf` is rewritten when a schema has patterns, so a nested `anyOf` is the shape that survives; it cannot tie the variant to the answer, so that link is enforced in Go. The prompt marks each such field "(only when the answer is ...)".

A path to an answer's field is typed as the field's type (graph checks, pickers, workflow outputs). At run time a path to a field of an outcome that did not happen reads as missing, as any absent field does. In YAML a field names its answer by label (`answer: Approved`, matched ignoring case); import gives it the id of the answer it creates. The classic and graph editors are unchanged: they keep `answer_id` as stored but do not show or set it: each saved field keeps its own by name (as it keeps its description), a new field never gets one, and a change of `answer_id` alone counts as a change to save.

**The new editor's outcomes (IMM-3197).** The new workflow editor (`/orgs/<org>/workflows/<id>/editor`, `ui/src/lib/components/workflowEditor/serverFlow.ts`) shows a step's fields as outcomes and saves them this way:

- A step with no named outcome saves no answers and shared fields (no `answer_id`). Named outcomes save as the step's `answers`, in order, each field with the `answer_id` of the outcome it sits in. A saved answer keeps its id across renames and moves. Conditions are never sent, so a condition set in the classic editor stays. An answer loaded or saved as one stays an answer even when it is the only one left and is called Done (only an outcome the editor made Done and never saved goes back to the implicit outcome).
- A new answer has no id until the server makes it, so a field naming one takes two writes: a PATCH of `answers`, then a PATCH of `output_fields` with the new ids. A new step with named outcomes is a create, then those two PATCHes. Saving pauses, with the reason in the title bar, while an outcome is being named, and on a name the server refuses (blank, over 50 characters, a NUL character, Any, more than 20 outcomes).
- Between the two writes of the implicit outcome becoming named ones, the server holds answers and shared fields. Before the first write the editor records, in this browser's `localStorage` under `huddle.workflowEditor.saveJournal.<workflow id>`, the step's id and the answer label each stored field will belong to; a successful write of that step's fields clears the entry.
- On load, a step fits when it has no answers and only shared fields, or answers and only fields naming them. A step with answers and only shared fields loads only when its journal entry matches (the same field names, every label one of its answers): it is shown as named outcomes with the recorded assignment and saved a moment later, finishing the second write. Otherwise, as for any step with answers and shared fields together, the workflow is read-only and points to the classic editor. Unmatched or stale entries are dropped on load.

**The new editor's for-each (IMM-3191).** In the new editor a for-each container calls a workflow (owner decision 2026-12-11: pick a workflow, drawn as nested). Its body picks one of the organization's workflows (searchable when long) or *New workflow…*, and once picked shows the workflow's name and its step names as small read-only cards; *Open* or the preview goes to that workflow's editor with `?parent=<this id>`, whose title bar then reads *Parent › Child* with the parent linking back (*Back* when the parent can't be read; a `?parent=` that is not a UUID is ignored). Leaving this way, or by any other move in the app (the parent link, the browser's Back), saves first and stays put, saying why, when the save fails or is paused. *New workflow…* saves, creates a workflow named *<this name> · for each <list>* (with 2, 3, ... when taken) with one input `item`, maps it to `{{item}}`, saves again, then opens it (if that second save fails, the error says the workflow was made and its link saves when the editor can save). The `item` input is required, so a child run for an empty item fails. The container saves as a `for_each` step in row order, linked by Any like any row: `list_path` is `steps.<source step name as a slug>.output.<field name>` (rewritten when the source step is renamed), with `concurrency`, `call_workflow_id` and `input_map` (kept as the server has it; picking a workflow with exactly one input maps it to `{{item}}`, otherwise the mapping starts empty and the body says to map inputs in the classic editor). It loads as a container only when its list path names a list field of an earlier prompt step whose slug no other step shares; anything else keeps the workflow read-only. Its fan-in is fixed: *Continue when all succeed* (ADR 0005 D7). *For each* is offered only on list fields of the implicit outcome (fields every outcome has): a named outcome's field is missing whenever another outcome is chosen, and the container runs whatever was chosen. A for-each over a named outcome's field (loaded so, or left when its step gets named outcomes) shows *<field> only exists when <outcome> is chosen* on the container and pauses saving until it is removed. Step slugs in the editor match the server's `stepSlugOf` character for character (Go's per-rune lowercasing: *Aİb* is `aib`).

**Typed checks.** For a step that declares fields, a `sub_workflow` or `for_each` step's input mapping and list path are checked against them: `unknown_field` when `steps.<step>.output.<path>` names a field (or an item field, or an index into a list) the step does not declare, and `not_a_list` when a for-each list path names a declared field that is not a list. Both are advice, never a gate. Free output, an ambiguous step name, and paths outside `output` (`answer`, `run_id`) are not checked. `outputPathType` also gives the type of a path, for the pickers of IMM-3178.

**UI.** The prompt dialog of the graph editor and the step form of the list editor have an **Outputs** section (`StepOutputs.svelte`, helpers in `ui/src/lib/api/outputFields.ts`): add, edit, move up or down and remove rows; each row has a label, a type menu and an optional description, and a list of objects has nested rows for the fields of each item. The name later steps read it by is made from the label (`Issue ids` is `issue_ids`) and shown under the row; a saved row keeps its name when its label changes, so references do not break. No JSON or identifier is typed. Controls are 44px and stack at 390px. A row with no label is left out when saving.

Prompt placeholders for declared fields and the pickers that choose a path by type are in "Pickers for wiring values" (IMM-3178) below.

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

- **No duplicate link**: one unique index on `(from_step_id, answer_id, to_step_id)` with `NULLS NOT DISTINCT` (migration 000119, ADR 0005 section 4.2; it replaced the one-link-per-output indexes of 000082). An output may link to several steps, but never the same target twice, and a second End link (a NULL target) is refused, for an answer and for Any alike. The handler holds the rest, below.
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

`POST` takes `from_step_id`, `answer_id` (omit for Any), `to_step_id` (omit for End) and `add` (IMM-3164). Without `add`, creating a link for an output that already has links **replaces** all of them, in one transaction under the workflow's row lock, so changing a target is one request (no delete-then-create gap). With `"add": true` it adds one more target to the output, a **parallel split**: 409 if the output already links to that target, 422 if the output would hold more than 10 links, and 422 if End would share an output with step links (an output either ends the run or goes to steps). `DELETE .../{linkID}` removes one link. An answer with links of its own follows only those; an answer with none follows all of Any's links. The snapshot orders the links of one output by the target step's position, then by link id, so the engine numbers branches the same way after a restart. A `from_step_id`, `answer_id` or `to_step_id` that is not of this workflow is 422; a workflow of another organization is 404. Every write also sets the workflow's `updated_at` and `updated_by`. Every query names both the workflow and the organization (`db/query/workflow_step_links.sql`), and `server/workflow_links_db_test.go` calls each with the wrong pair.

### Validation: advice, never a gate on writes

The issue's "a workflow whose branch does not reach End cannot be saved" was relaxed by the owner (2026-12-02) into two warnings that **never block a write**. A link write is never refused for them. The list route returns them with the links as `validation: {ok, warnings}`: `ok` is true when there is nothing to warn about and is advisory; `warnings` is the list. They are computed on every read, not stored, by `validateGraph` in `server/workflow_graph.go`.

| warning | meaning |
|---|---|
| `unreachable` | no path from the first step (position 0) reaches the step |
| `no_exit` | no path from the step reaches an output that ends the run: **a loop with no way out**, where every output of every step in a cycle points back into it (or leads into one) |
| `no_steps` | the workflow has no step, so nowhere to start |
| `missing_workflow` | a sub-workflow or for-each step has no called workflow (never set, or deleted). **Blocks a run.** |
| `no_list_path` | a for-each step has no list path. **Blocks a run.** |
| `missing_input` | a required input of the called workflow has no mapping (or a blank one). **Blocks a run.** |
| `undeclared_input` | the mapping names an input the called workflow does not declare. **Blocks a run.** |
| `join_single_branch` | the splits upstream of a join each have only one branch that can reach it, so it waits for nothing |
| `join_without_split` | no split is upstream of the join, so it passes through. Not raised for a **start split**: the step at position 0 is a join whose Any links to two or more steps (the run's root passes through it and splits; IMM-3190, ADR 0005 4.3 rule 4) |
| `joins_disagree` | the branches of one split can reach joins with none in common, so they never meet |
| `unknown_step_ref` | an input mapping or list path names a step that is not in the workflow |
| `ambiguous_step_ref` | it names a step name that two steps share as a slug |
| `unknown_field` | an input mapping or list path reads a field a prompt step that declares outputs does not declare (IMM-3176) |
| `not_a_list` | a for-each list path names a declared field that is not a list (IMM-3176) |

A split is an output with two or more links. The warnings of the kinds are computed against the live called workflows on the links list, and against the snapshot's called workflows at start (below). The typed warnings `unknown_field` and `not_a_list` came with declared step outputs (IMM-3176); `missing_output_source` and `gate_without_answers` come with the issues that add what they check.

An output "ends the run" when it has an explicit End link, or has no link of its own and Any is unlinked or Any is End. A cycle is fine as soon as one output leaves it, whether by an End link or by being unlinked: the review loop of the issue-flow example (a blocking-findings answer links back to the fix step, and Any is left unlinked or linked to End). The **loop cap** (for example 3 review rounds) is a run-time concern and is not built or checked here.

**The run step (a follow-up, not built here) must refuse a workflow that has a `no_exit` warning.** An `unreachable` step is only dead weight and does not stop a run.

### UI

Each output of each step in `WorkflowSteps.svelte` (every declared answer and `Any`) has a target picker: a native `select` listing the no-link choice (`Follows Any` for an answer, `Ends the run (no link)` for Any), each step of the workflow and `End`. It is a list, not a canvas graph. Changing it sets or clears the link (one request) and reloads the advice. A reader sees the same targets as text: an unlinked output reads `Ends the run`, and an unlinked answer whose Any is linked reads `<target> (follows Any)`. A line `Check this workflow: N warnings` (or `No warnings.`) summarises the advice, and each warning is shown as an amber warning, not an error, on its step. The pickers are 44px high and wrap at 390px.

## Canvas graph editor UI (IMM-3038, story IMM-3033; polished in IMM-3042; on Svelte Flow in IMM-3168)

The workflow page's Steps section (`WorkflowEditor.svelte`) opens on the graph canvas (`WorkflowCanvas.svelte`) for everyone, with small **Graph** and **List** glyph toggles; the list editor (`WorkflowSteps.svelte`) stays as the path with no dragging, for keyboard and screen readers. The editor fills its container (the Steps section) in width and height and sits directly under the heading. The canvas is built on **Svelte Flow** (`@xyflow/svelte`, MIT, pinned to an exact version, IMM-3168), which owns pan, zoom, pinch, node dragging, the connection line, handle hit tests and link-end reconnecting. The card, the Start node and the link are Svelte Flow custom nodes and a custom edge (`WorkflowStepNode.svelte`, `WorkflowStartNode.svelte`, `WorkflowLinkEdge.svelte`); `WorkflowCanvas.svelte` keeps what the workflow means: which writes a gesture makes, in what order, and what is said when one fails. The API calls are unchanged. Cards have a fixed layout (`ui/src/lib/workflowCanvas.ts`: row heights, the automatic layout of unplaced steps, and `route()`, the pure link routing), so a card's size is set, not measured. Svelte Flow reads mouse and touch events on a handle (a pen arrives as a mouse), and pointer events elsewhere. The look: no dot grid, the theme's surface token as the background, a light 1px card border (`--divider`); every glyph is small, with its 44px touch target as an invisible hit area. Text inputs, selects and textareas are tight and rounded site-wide from one rule in `ui/src/app.css` (zero specificity, so a component can override it); on a coarse pointer they keep a 44px height.

- **Card**: an input handle on the left; a drag handle (only the handle starts a move, so text stays selectable); the name, edited inline (saved on change); a prompt preview; Edit prompt (a floating dialog, 20000 characters, with the skill name); a small `×` in the corner deletes the step (confirmed). There is no Make first: the Start node does that. Server warnings (`unreachable`, `no_exit`) show on the card they are about.
- **Outputs**: one handle on the right per declared answer, a small `+` button on the same column below them (adds an answer: label and condition only, with no follow-step choice; the answer is created unlinked, so it follows Any, and its new output handle is highlighted for a few seconds so you can drag from it to a step), and `Any` last, which has no remove, label or condition. A mouse over an answer's row, focus in it, or a tap on its label reveals a small `×` that removes the answer; until then the control takes no pointer, so a stray tap on the label's end deletes nothing (touch taps twice). A tap on an output handle opens its dialog (the click that ends a link drag is not a tap): label, condition, **Next step** (the non-drag link picker: no link, any step, or **Ends the run**) and Remove answer. Unlinked outputs keep the existing meaning: an answer follows Any, an unlinked Any ends the run.
- **Start node**: an implicit node with one output, linked to the first step (`position` 0). It has no row in the database and no field in the API; its place is kept in this browser (`localStorage`, key `huddle.workflow-start.<workflow id>`), and until it is moved it sits left of the first step. Dragging its output to a card makes that card first (PATCH `position: 0`; nothing is sent if that card is already first); dragging it to empty canvas creates a step there and makes it first. Its body moves it.
- **End**: there is no End node. An unlinked output already ends the run, and Any's rule still applies. **Ends the run** in an output's dialog is an explicit End link (`POST links` with a null `to_step_id`), drawn as a small end marker on the output with no line. It is how a workflow says "this answer ends, everything else goes to Fix".
- **Creating steps**: double-click empty canvas creates a step with its input handle at that point (one `POST steps`, one `PUT steps/layout`). Dragging an output to empty canvas does the same and links that output to the new step (one create, one link, one layout write). A drop on a card's body that is not its input handle does nothing.
- **Links**: drag from an output to another card's input handle (Svelte Flow's connection radius: 30px, and at least 44 screen pixels at any zoom), which calls `POST links` (replacing that output's link). Tap a link, then Remove link. A link leaves its output eastward and enters its input from the west, bending only at right angles (`route()`): a Z in the gap between the cards when the target is to the right and nothing is in the way, otherwise out east, around above or below every nearby card, and in from the west (so a link that points back never runs under either card). The routing is a pure function with unit tests, drawn by the custom edge from the handle positions Svelte Flow measures; if every candidate is blocked the shortest is drawn.
- **Rerouting a link (IMM-3045)**: tap a link (or, with a mouse, hover it) and a small handle appears on each end, on the line just outside the output and just before the input handle (Svelte Flow's `EdgeReconnectAnchor`, in the custom edge); each has a 44px hit area at any zoom (the reach grows as the view zooms out, and on a very short link the source handle shrinks so it cannot steal the target's). Readers see none. Dragging the **target** end to another card's input handle re-links that output (`POST links`, which replaces its link); to empty canvas it creates a step there linked from that output; back on its own target, on a card body or cancelled it changes nothing. Dragging the **source** end to another output (any card, `Any` included) moves the link: `POST links` for the new output first, then `DELETE` the old output's link. A fan-in (two outputs to one target) is valid, so the order matters: a failed `POST` changes nothing, and a failed `DELETE` leaves two links to the target, which the canvas shows, with a message that the new link was made but the old output could not be cleared, and a reload. A confirmation names what changes before anything is sent when the new output already goes somewhere else (that link is replaced), when the moved link was an answer's (that answer then follows Any, naming Any's target, or ends the run if Any is unlinked), or when it was Any's (the step's unlinked answers stop following Any and end the run). Dropped on nothing, or on its own output, nothing happens. Start's link offers only its target end: dropping it on a card makes that card first, on empty canvas creates a first step, and on the first card sends nothing. An explicit End link (null target) is drawn as a marker, not a line, so it has no handles; change it in the output's dialog (Next step). Keyboard and screen-reader users use that dialog for every link.
- **View**: drag empty canvas to pan; zoom with the glyph buttons (top-right corner, with Add a step and Fit), the wheel or a pinch. Unplaced steps (null `canvas_x`) are laid out in columns by distance from the first step; a placed step is never moved by it. Nothing is saved until a card is dragged: then the moved cards go in one `PUT steps/layout` after 400 ms of quiet. A refused layout (422) shows the server's words and refetches.
- **Readers** see the same canvas with the Start node, pan, zoom and Fit and no other control: nothing is draggable or connectable, no link end handle or Remove link is offered, and the handles on the cards are inert dots (Svelte Flow places a link by its handles, so they are drawn but cannot take a pointer). Every write is the server's decision and its words are shown.

### Step kinds and parallel links in the editors (IMM-3169)

- **Node per kind.** `WorkflowCard.svelte` is the frame every card shares (input handle, head with the name and a kind tag, outputs, warnings); the kinds fill its body: `WorkflowStepNode` (prompt), `WorkflowJoinNode`, `WorkflowSubWorkflowNode` and `WorkflowForEachNode`. The Svelte Flow node `type` is the step's `kind` (a step with no kind is a prompt). A join and a for-each have the **Any output only**: no declared answers and no `+` row, so their card is shorter (`outputRows` in `workflowCanvas.ts`). A sub-workflow keeps its declared answers (matched by label against the called run's final answer) and Any. The server's warnings show on the card as for a prompt step.
- **Creating a kind.** The toolbar has a kind select (Prompt, Join, Sub-workflow, For each) beside Add a step; the new step is created with that `kind` (a double-click on the canvas, or a drag to empty canvas, always makes a prompt step). The list editor's form has the same Kind select; it is disabled when editing, because a step's kind is fixed.
- **Sub-workflow and for-each fields.** A card's *Edit workflow* / *Edit loop* button (canvas) or the step form (list) opens `WorkflowKindFields.svelte`: a picker over the organization's workflows (`GET workflows`), one mapping field per declared input of the chosen workflow (a stale mapped name is shown so it can be cleared), and for a for-each the list path and *Items at once* (1 to 4). Saving sends `call_workflow_id` (null clears), the whole `input_map` (blank values left out) and, for a for-each, `list_path` and `concurrency`. The list is chosen from a menu of the list fields of the steps that can run before this one, and each input is a prompt-style field with the same menu (see "Pickers for wiring values"); nothing is typed as a path.
- **Parallel links.** An output may hold up to 10 links. Dragging a second link from an output that already goes to steps **adds** a branch (`POST links` with `add: true`; dropping on a step it already reaches sends nothing); the first link of an output, and a link to End, are plain replaces as before. Every link is its own edge, and *Remove link* deletes that link by its id only. Dragging the target end of **one link of a split** to another step swaps just that link (an add, then a remove); on an output with a single link it replaces as before. `workflowLinks.set` takes an `add` flag and sends `add: true` only when set.
- **Next steps picker.** The output dialog's *Next step* select is now *Next steps* (`LinkTargetsPicker.svelte`): a checkbox per step and *Ends the run*, which excludes the others. Saving plans the fewest writes (`planTargets` in `workflowLinkPlan.ts`): picking from nothing is a replace for the first target and adds for the rest, a dropped link is removed by its own id and the others stay, End alone is one replace.
- **List editor.** An output with at most one link keeps its single select (a change replaces the link). Next to it an *Add a parallel next step* select adds a branch (`add: true`). An output with several links lists each target with its own *Remove* button and the add select; a reader sees the targets joined with `(in parallel)`. Join, sub-workflow and for-each rows show their kind and what they run.

- **The list editor** (`WorkflowSteps.svelte`) stays the keyboard and screen-reader path: everything the graph does with a drag, the list does with a form control. The graph is for sighted pointer use; its card controls and link dialog are also reachable by keyboard (Tab, Enter on an output or a link), but it is not the screen-reader path.

## Step groups (IMM-3170)

Visual only (owner decision 1, ADR 0005 section 4.4): a group is a labelled, coloured box on the graph editor's canvas around some of a workflow's steps. It never changes how a run executes, and it is not in the run snapshot (`RunSnapshotStep` has no group), so an edit to a group never reaches a run in flight.

**Personal tokens.** A personal token with the `manage_workflows` scope reaches the group routes (list and create, rename or recolour, delete) as it does the step and link routes, under the same `WorkflowSteps` permissions; `run_workflows` does not.

**Data (migration 000121).** `workflow_step_groups` (`id`, `workflow_id` cascading, `label` 1 to 100 characters trimmed, `color`, `created_by`, `updated_by`, the timestamps, `UNIQUE (id, workflow_id)`) and `workflow_steps.group_id`, with a composite foreign key `(group_id, workflow_id)` so a step cannot join another workflow's group, and `ON DELETE SET NULL (group_id)` so deleting a group keeps its steps. A step is in at most one group; groups do not nest. `color` is one of `gray` (the default), `blue`, `green`, `amber`, `red`, `purple`, `teal` or `pink`: a name the UI maps to its theme tokens, never a hex value. At most 50 groups per workflow (422 past it). No geometry is stored: the box is the bounding box of its member cards plus padding, so it cannot disagree with the cards. Whether a group is collapsed is a view preference kept in this browser (`localStorage`, key `huddle.workflow-groups-collapsed.<workflow id>`), not a shared edit.

**Routes**, under `/api/v1/orgs/{orgID}/workflows/{workflowID}`, with the permissions of the steps (`WorkflowSteps`, in the organization; every handler refuses a token):

| route | operation | permission |
|---|---|---|
| `GET .../groups` | `list-workflow-groups`, oldest first | `WorkflowSteps: Read` |
| `POST .../groups` (201) | `create-workflow-group`: `label`, optional `color` | `WorkflowSteps: Create` |
| `PATCH .../groups/{groupID}` | `patch-workflow-group`: `label` and `color`, each kept when omitted and never null | `WorkflowSteps: Patch` |
| `DELETE .../groups/{groupID}` (204) | `delete-workflow-group`: the steps stay, in no group | `WorkflowSteps: Delete` |

Membership is the step's `group_id` (a uuid or null, on every step the API returns). `PATCH .../steps/{stepID}` takes `group_id`: omitted keeps it, null clears it, and the id of a group of another workflow (or a missing one) is 422. The create route has no group (create the step, then patch it). A group write touches the workflow's `updated_at` and `updated_by`, as a step write does, and takes the workflow's row lock. A group of another workflow or organization is 404.

**Canvas.** `WorkflowGroupNode.svelte` is a Svelte Flow custom node drawn under the cards: a dashed frame in the group's colour with a head holding a collapse toggle (everyone), and for a manager the name (edited in place), a colour select and a delete glyph (a confirmation says the steps stay). A group with no members draws nothing; put a step in it from the step's Group select. The box is `groupBox()` in `ui/src/lib/workflowGroups.ts`. A card dropped inside a box joins that group and one dropped outside the box of its own group leaves it (`regroup()`): the boxes tested are those of the other members, so the box a card is dragged out of has already shrunk back around the rest. A card alone in its group stays in it unless dropped into another (use the Group select to empty one). Each drop that changes membership is one `PATCH steps/{id}` with `group_id`. A **Group steps** glyph in the toolbar opens a form (name, colour, which steps) that creates the group and patches each chosen step.

**Collapsed.** A collapsed group is one box (the card width by 64 px) at the top left of its expanded box, and its members are hidden. A link between two members is hidden; a link that crosses the box ends on the group's own two handles (one in, one out), drawn once per pair of ends. Those rerouted lines are not links a person can select, reroute or remove (`grouped` in the edge data); expand the group to edit them. Start's line goes to the group when the first step is inside it. While collapsed a group's members are hidden, so a card cannot be dragged in or out, and a card dropped on the collapsed box does not join it: expand the group first. If the groups cannot be read, the remembered collapse state is kept rather than pruned.

**List editor.** `WorkflowSteps.svelte` shows the group as a heading (an `h3` in a list item, in the group's colour) where a run of steps in one group starts, and a "No group" heading where steps leave groups, when the workflow has any group. A step's form has a Group select (sent only when it changed), and a manager has a Groups section below the list to add, rename, recolour and delete groups (including empty ones). A reader sees the headings only. If the groups cannot be read the steps are still shown, ungrouped.

**The new editor's groups (IMM-3190).** The new workflow editor (`ui/src/lib/components/workflowEditor/serverFlow.ts`) saves a row of two or more steps as a step group (label `Group 1`, `Group 2`, ..., kept once made) whose members carry its `group_id`, and gives the group its run shape with links. A **sequential** group chains its members left to right by Any: the row before links to the first, the last links to the row after. A **parallel** group is a split and a join: the row before links its Any to every member (a set for the first, `add` for the rest; at most 10 members, the server's cap on an output), each member's Any links to a hidden `join` step the editor creates and owns (named `Join: <group label>`, numbered when a step already has that name, in no group, placed right after the members), and the join's Any links to the row after (or nothing when the group is last). A run starts at the step at position 0 and is not inside a split there, so a parallel group as the **first row** gets a second hidden join at position 0 (`Start: <group label>`) whose Any splits to the members: a join outside any split passes through at once, and the graph warnings treat it as a start split (no `join_without_split`). A run holds at most 100 branches, closed ones included (*Caps*), so saving pauses when one pass through the flow would open more: the run's root plus a branch per step of every parallel group, at most 99 parallel steps in all. Switching mode, adding or removing members, and ungrouping rewrite the links and create or delete the joins; a row back to one step deletes its group (its steps stay, in no group). On load a workflow is editable when its steps form exactly these shapes: plain chains, a group whose members are chained, or split from one step and all linked to one join in no group. Joins are not drawn; they belong to their group. A group of one, a group around steps that are not one row, or a join no group owns is read-only. **This is new with IMM-3190:** a workflow whose classic-editor groups do not match a row (a group of one step, or members that are not one row) was editable in the new editor before and now opens read-only; ungroup or regroup it in the classic editor to edit it here. If the groups cannot be read at load, the workflow opens read-only with that reason, since a save could not tell its groups apart. Parallel groups show only "Continue when all succeed" (the join waits for every branch and fails if one failed); the other rules wait for IMM-3193.

**The new editor's Repeat (IMM-3194).** A Repeat container (made from a step's menu, only for a step alone in a plain row) runs its steps in sequence and goes round again until the last step picks a chosen outcome. It is no server group and has no step of its own: it saves as links. Each step's Any links to the next, and the last step's Any links back to the first, so every outcome but one goes round again. The *until* outcome is one of the last step's answers and carries a link of its own (an answer with links of its own follows only those, not Any) to the next row's entries, or to the next row's `for_each` step when a for-each follows. When the Repeat is the last row that link is an explicit End link: left unlinked, the answer would follow Any round the loop and the workflow would have a `no_exit` warning. The until needs a named outcome on the last step, so saving pauses (*Give <step> outcomes*) until it has one; *Add outcomes* gives it Done and Try again with Done picked, as one edit. A step dragged in as the last step with named outcomes starts with its first named outcome picked. **Load rule:** a workflow loads as a Repeat only when, from a plain prompt step, the Any links form a single chain of plain prompt steps back to the first step, and the last step has exactly one answer link (its until), to the next row or to End; anything else is read-only. A Repeat never holds a group, a for-each or another Repeat. **Cap:** the engine lets a step run 3 times in all in a run (the first pass and 2 repeats, ADR 0005 5.6) and a fourth fails the run, so a Repeat goes round at most 3 times; the container says so.

Tests: `server/workflow_groups_test.go` (the handlers over a memory store), `server/workflow_groups_db_test.go` (the foreign key, the keep-steps delete and the CHECKs over Postgres), the groups rows of `cmd/huddle-go/workflows_test.go` (permission matrix), `ui/src/lib/workflowGroups.test.ts` (box, regroup, collapse storage), `api/workflowGroups.test.ts`, and the "step groups" blocks of `WorkflowCanvas.test.ts` and `WorkflowSteps.test.ts`.

## Approval gates (IMM-3179)

A step of kind `approval` (migration 000123) stops its branch until a person answers. It has a `prompt` (the message, a template that may read inputs and earlier steps), `show_outputs` (up to 10 earlier-output paths such as `steps.build.output.url`, shown under the message), declared `answers` (at least one; 422 otherwise, and the `gate_without_answers` graph warning blocks a run) and optional `output_fields` (a field named `comment` is refused: the comment is always kept). A gate has no skill, profile or limits.

When the walk reaches a gate it renders the message and the shown outputs once, stores them in `workflow_run_steps.request`, sets the execution and the run to `waiting` (the run read carries `waiting_gates`, counting the gates waiting in the run and every child run under it), starts no session, and writes a notice in the previous step's session (`workflow_approval_needed`) and an `integration_outbox` row of kind `workflow_approval_needed`. Other branches go on running. A gate does not count against the session cap.

**Answering.** `POST /api/v1/projects/{projectID}/workflow-runs/{runID}/steps/{executionID}/answer` (operation `answer-workflow-gate`, needs `Workflows: Run`; a personal token with `run_workflows` reaches it) with `{answer_id, comment?, output?}`. The first answer wins through one conditional UPDATE: a second is 409, as is an answer to a gate that is not waiting or a run that ended. 404 when the run or execution is not in the project; 422 for an unknown answer, a comment over 10000 characters, or an unknown or mistyped output field. The gate's output is `{answer, output: {comment, ...fields}, answered_by}`, so a later step can read `steps.sign_off.output.comment` and an answer's link can loop back (a "Request changes" loop is capped at 3 executions of the gate). The previous session gets a `workflow_approval_answered` notice.

**Run tree.** A gate in a child run is answered through the child's own run id. While a child waits at a gate its parent's sub-workflow step stays running and the parent, and the top run, show `waiting`. A gate holds no session slot of the tree. Cancelling the top run cancels gates waiting in its children.

**Restart and cancel.** A waiting gate survives an API restart (the frontier is rebuilt from rows and the gate is re-armed; an answer given while the server was down is picked up). Cancelling the run cancels the waiting execution. There is no timeout.

**UI.** The Approval kind is on the canvas (`WorkflowApprovalNode.svelte`, edit dialog with message, outputs to show, answers and fields) and in the list editor; a new gate starts with the answers Approve and Request changes. The run page shows a "Waiting for you" card (`WorkflowGateCard.svelte`) with the message, the shown outputs, a comment box, a field per declared value and a button per answer; a reader without `Workflows: Run` sees the card without the form. The run graph marks the gate Waiting for approval, and the sessions list's workflow line reads "Waiting for approval". YAML carries `kind: approval` with `show`.

## Inputs (IMM-3034)

A workflow declares **named inputs** that the person starting a run fills in (owner decision, 2026-12-04). A step's prompt uses a `{{name}}` placeholder for each, substituted when the run executes the step (the engine, IMM-3035: this story stores and validates, it does not substitute). They are a jsonb array `inputs` on `workflows` (migration 000101), edited with the workflow: `POST` and `PATCH .../workflows` take `inputs`, and every workflow read returns it (an empty list, never null). On `PATCH`, `inputs` is the whole new list, omitted keeps it, null is 422, and an empty list removes them all.

Each input is `{name, label, required, description}`:

- `name`: `[a-z][a-z0-9_]*`, at most 40 characters, unique in the workflow. It is the placeholder name.
- `label`: 1 to 100 characters once trimmed. `description`: at most 500, empty allowed. `required` defaults to false.
- At most 20 inputs. A NUL character anywhere is 422, as elsewhere. The table repeats the shape and the cap as a CHECK; the handler decides the rest.

**Writing placeholders (IMM-3180).** In both editors the prompt box (`PromptField.svelte`) opens a list of the declared inputs when `{{` is typed: type to filter, arrow keys, Enter or Tab (or a tap) to insert `{{name}}`, Escape to close just the list. A `}}` already after the caret is reused, never doubled. The list is built from the same model as the pickers ("Pickers for wiring values"), so it also offers earlier steps' fields. A `{{name}}` that names no declared input is listed as a warning under the field (the engine would leave it as written); it uses the same placeholder rule as the engine. The caret logic is pure code in `ui/src/lib/promptPlaceholders.ts`. No API change.

### Pickers for wiring values (IMM-3178)

Nobody types a path or JSON to wire a value. Every place that takes a value offers a menu of what is available at that step, built by one model, `availableValues` in `ui/src/lib/workflowValues.ts` (pure code, tested in `workflowValues.test.ts`):

- **What is offered.** The workflow's inputs; then, for each step that can run before this one, its *Answer chosen* and each declared output field (with the field's type), or for a step with free output its whole output; for a sub-workflow step the called workflow's declared outputs; for a for-each step its counts (`count`, `finished`, `failed`, `skipped`). A join is never offered. A step whose name another step shares is left out (its path would be ambiguous).
- **Which steps can run before.** The steps a path of links leads from to the step being edited (any link; the engine decides at run time which answer is taken, so this is the most it can see, ADR 0005 5.6). A step in a loop sees its own earlier round. A step that is not saved or not linked yet sees only the inputs, so link it after the step it reads, then pick.
- **Type filters.** A for-each's list picker offers only `text_list` and `object_list` fields (and the called workflows' list outputs). A workflow output's source menu offers answers and declared fields, never an input or a whole output. Input mappings are text, so they take any type (a list or object is written as compact JSON).
- **For-each item.** In a for-each's input mapping the menu also offers the item as the chosen list shapes it: `{{item}}` for a list of text, `{{item}}` (the whole object) and `{{item.<field>}}` for each field of a list of objects, and `{{item_index}}`. Before a list is chosen it offers `item` and `item_index`.
- **Where it is used.** `ValuePicker.svelte` is the one menu: a native `select` grouped by source, each entry showing its type in words (keyboard and screen reader friendly, and the phone's own menu at 390px). It chooses the for-each list (`WorkflowKindFields.svelte`) and a workflow output's source (`WorkflowOutputs.svelte`), and as an *Insert value* menu under `PromptField.svelte` it writes `{{path}}` at the caret in a prompt, a gate message and each sub-workflow or for-each input. The `{{` autocomplete in `PromptField` is fed by the same list.
- **Stale references.** A saved list path or output source that is no longer offered (a field renamed or removed, or a step that cannot run before this one) stays in its menu as "(no longer available) ..." so it is seen and can be replaced. The server's graph warnings (`unknown_field`, `not_a_list`, `unknown_step_ref`, `missing_output_source`) show on the step in the list editor and on the card in the graph editor, as before.
- **Prompt steps.** A prompt step's prompt now resolves `{{steps.<step>.output.<field>}}` and `{{steps.<step>.answer}}` (`buildStepPrompt` in `server/workflow_engine.go`, with the same resolver and visibility as a gate's message); `{{item...}}` is not available there. Typed `{{...}}` keeps working. **Existing prompts change:** a `{{steps.<step>...}}` already written in a prompt step's prompt was left as written before; it is now substituted. An execution that stored no output still answers `{{steps.<step>.answer}}`, a join's execution can be read like any other, and each substituted value is cut at 8 KB with a ` [truncated]` marker.

## Step profile (IMM-3034)

A step may choose the **profile** it runs on (owner decision, 2026-12-04), such as `coder` or `reviewer`; empty is the project default. It is stored **by name** in `workflow_steps.profile_name`, exactly like `skill`: the name rule is the same (`skills.ValidateName`: lowercase letters, digits and single hyphens, at most 64), there is no foreign key, and the name is resolved when the run executes the step, through the running project's profile tiers (project, then organization, then install, as dispatch does). The server does not check that it exists. The step routes take and return `profile` as they do `skill` (omit to keep on `PATCH`, null or empty clears), and the step editor has a *Profile (optional)* field.

## Step resource limits (IMM-3094)

A step may set the pod limits of its session: `memory_limit`, `memory_request` and `cpu_limit`, Kubernetes quantities (`6Gi`, `1500m`) stored as nullable text in `workflow_steps` (migration 000108). They are checked with `runtime.Resources.Check` as an image's are (422: a quantity above zero, memory at most 8Gi, cpu at most 4) and held to the install's resource ceiling (below). The step routes take and return them as they do `profile` (omit to keep on `PATCH`, null or empty clears; on create, omitted is unset), and a run's snapshot carries them. The value applies to runs started after the edit. Precedence, resolved per field by `resolveResources`: **the step's value, then its profile's, then the image's (or the driver's default)**, so a step that sets only `memory_limit` still gets its profile's `cpu_limit`. The resolved profile-and-step limits are stored with the session (`session_resources`) so a resume gets the same pod. See `docs/profiles.md` for the profile's own limits.

**The install ceiling.** Workflow Managers set steps and any Contributor's run launches them, so a step may raise a field only up to the larger of the image's value and the global Admin's ceiling (`docs/harness-images.md`, "The profile and step resource ceiling"); above it the save is a 422 that says the Admin can raise it, and a step may always lower a field. A step request is held to the step's own limit, or to the most a limit may be here when it sets none, because the profile and image it merges with are only known at the run. The run's launch is authoritative: it clamps each profile and step field to the bound and then lowers a memory request above the merged memory limit to that limit (a profile request of 2Gi under a step limit of 1Gi runs with a 1Gi request), logging what it changed.

## Runs (IMM-3034)

A run is one execution of an organization's workflow **in a project**. The routes are **project routes**, because a project runs its organization's workflows:

| route | operation | permission |
|---|---|---|
| `GET /api/v1/projects/{projectID}/workflow-runs` | `list-workflow-runs`, newest first, optional `workflow_id`, `status`, `limit` (1 to 200, default 50) and `before` (see *Paging*), no snapshots | `WorkflowRuns: Read` in the project |
| `POST` the same path (201) | `start-workflow-run` | `Workflows: Run` in the project |
| `GET .../workflow-runs/{runID}` | `get-workflow-run`, with the snapshot and the step executions | `WorkflowRuns: Read` in the project |
| `POST .../workflow-runs/{runID}/cancel` | `cancel-workflow-run` | `Workflows: Run` in the project |

**Who sees a run** (owner decision, 2026-12-04, "project readers see runs"): everyone who may read the project's agents sees every run of the project and its step sessions, not only the starter. The read routes check a resource of their own, **`WorkflowRuns: Read`** (`roles/roles.go`), held by the Contributor and every role that inherits it (Project Manager, Organization Manager, Admin and Owner), exactly the roles that hold `AgentMessages: Read`. They deliberately do **not** check `Workflows: Read`: the organization's Workflow Manager holds that at organization scope, which reaches every project of the organization, and a run's inputs and outputs are the project's content (`docs/roles.md` says that role gives no access to any project's agents). The Workflow Manager therefore holds none of the four run routes, and neither does a Provider Manager or the install Admin. Start and cancel stay `Workflows: Run` in the project. No token holds any of it and every handler refuses one. `cmd/huddle-go/workflowruns_test.go` (`TestWorkflowRunRoutesPermissionMatrix`) pins the table against the real route table and role definitions. (`docs/roles.md` also says a run needs `AgentMessages: Create`; see *What the engine must do* below.)

**Start** takes `workflow_id` and `inputs` (name to string). It is 404 for a workflow of another organization than the project's (the query joins the two). It is **422**, storing nothing, for:

- a workflow with a `no_exit` warning (a loop with no way out), or with no steps (`no_steps`), or with a `missing_workflow`, `no_list_path`, `missing_input` or `undeclared_input` warning, in the workflow or in any workflow it can call (the message then says `in workflow "X"`): the warnings come back as details of the error, with location `kind:step_id`. An `unreachable` step does not stop a run (see *Links*);
- an input the workflow does not declare;
- a required input that is missing or blank;
- a value over 10000 characters, or a NUL character.

A run is stored **`pending`** and stays so until the engine (IMM-3035) picks it up. The seam is the `server.WorkflowRunner` interface (`Start(ctx, runID)`, `Cancel(ctx, runID)`), which `WorkflowRunAPI.WithRunner` takes; it is wired to a no-op, so nothing executes. Both calls come after the database write and their errors are only logged, so the engine must also pick up runs that are `pending` when it starts (`workflow_runs_open` indexes them).

**The snapshot.** A run stores the workflow as it was when it started (`workflow_runs.snapshot`): its name and description, inputs, steps (name, prompt, skill, profile, position, answers with their ids) and links. It is read in one repeatable-read transaction and is what the engine walks (since IMM-3164 each step also carries its `kind`, `call_workflow_id`, the callee's name, `input_map`, `list_path` and `concurrency`, and the links of an output are in branch order, see *Links*; and `called` holds **every workflow the run can call, keyed by workflow id, each once** (ADR 0005 D6): the callees of its steps, theirs in turn, a workflow that calls itself or another that calls it back read once. A callee that is not in the project's organization is 422. A called entry has no `called` of its own. Nothing is read from the live tables after the start), so editing or deleting the workflow, or a step, never changes a run that has started. That is why the table copies `workflow_name`, why `workflow_id` is `SET NULL` when the workflow is deleted (a run is history and stays), and why `workflow_run_steps.step_id` has no foreign key. The cost is a few KB of jsonb per run, and the list leaves it out. The alternative, resolving steps live, would let an edit change a step mid-run and a deleted step break one.

**Tables** (migration 000101):

- `workflow_runs`: `project_id` (cascade), `workflow_id`, `workflow_name`, `status` (`pending`, `running`, `finished`, `failed`, `cancelled`; the last three are final and carry `finished_at`, a CHECK), `inputs` (the values given), `snapshot`, `error`, `started_by`, `cancelled_by`.
- `workflow_run_steps`: one row per execution of a step, `seq` unique in the run (a step in a review loop runs more than once), the snapshot's `step_id` and `step_name`, `status`, `answer_id` and `answer` (the label chosen, `Any` when none matched, empty until it has answered), `output` (the structured JSON, which later steps receive), `session_id` (the step's own session: one session per step, owner decision) and `error`. `session_id` has **no foreign key**: every foreign key onto `sessions` must cascade (`TestDeleteConversation` pins that), and deleting a session must not delete the record of the run, so a deleted session leaves the id dangling and the run view must tolerate it.

**Cancel** marks a `pending` or `running` run, and its `pending` or `running` executions, `cancelled`, records who did it and tells the runner to stop the current step. A run that has already ended is 409. Every run query names the project, so a run of another project (including another project of the same organization) is 404 and is not changed; `server/workflow_runs_db_test.go` calls each query directly with the wrong project. The Run button and the run view are IMM-3036 (see *The run UI* below).

**Paging.** The list is keyset paged on `(created_at DESC, id)`, the order of the `workflow_runs_project_created` index. A page holds at most `limit` runs; when there may be older ones the answer carries `next_before`, an opaque cursor that the next request passes as `before`. The last page has no `next_before`, and a page that holds exactly the remaining runs is the last page (the query asks for one row more than it returns). Runs created at the same instant are ordered by id, so a page boundary never skips or repeats one. `status` narrows the list to one status and composes with `before`. A `before` the API did not return is 422.

**Output cap.** `workflow_run_steps.output` is bounded by a CHECK, `pg_column_size(output) <= 65536` (64 KiB, measured on the value being written, before TOAST compression). It is the engine's cap: the engine must refuse or truncate a larger structured output itself and fail the step with a readable `error`, because the write would otherwise fail.

### The run UI (IMM-3036)

- **Where.** A project's page has a **Workflows** tab, `/projects/<slug>?tab=workflows` (`projectWorkflowsHref`), and `&run=<id>` opens one run. The tab shows to a caller `/me` says holds `Workflows: Run` or `WorkflowRuns: Read` in the project (`projectAccess(me).canRunWorkflows` and `canReadWorkflowRuns`, `PROJECT_WORKFLOW_RUN_ROLES` and `PROJECT_WORKFLOW_RUNS_READ_ROLES`, both checked against `role-permissions.json`, which `db/uiroles_test.go` now also generates for these two permissions). The server decides; a refusal is shown in its words.
- **Run.** With `Workflows: Run` the tab lists the organization's workflows through the project route `GET /api/v1/projects/{projectID}/workflows` (`list-project-workflows`: id, name, description and declared inputs, no steps or prompts; `Workflows: Read` in the project, so a person bound in the project only, a Contributor, reaches it, which the organization's own list `GET /orgs/{orgID}/workflows` does not; the Workflow Manager reaches it too, being Workflows: Read at the organization, and it shows only workflow content), each with a Run button that opens a form with a field per declared input (required ones marked). Start calls `POST workflow-runs` and opens the new run. A 422 (a missing input, or the `no_exit` and `no_steps` warnings) stays in the form in the server's words.
- **From the sessions page (IMM-3172).** The + button of the sessions pane header is a menu (`MenuButton`, IMM-2808) with *New session* and *Run workflow* when the viewer holds `Workflows: Run` in at least one project (`projectAccess(me).canRunWorkflows` over the viewer's projects); otherwise it stays the plain New session link. *Run workflow* opens `RunWorkflowDialog.svelte`: a project picker (only when there are several; the page's project filter is the default), then that project's workflows from `GET /api/v1/projects/{projectID}/workflows`. Picking one opens the same `WorkflowRunForm` as the Workflows tab, and Start opens the new run's page. Test: `SessionsPaneHeader.test.ts`.
- **Runs list.** Newest first, with a status filter (changing it starts again from the newest) and an *Older runs* button that passes `next_before` back as `before`. Each row names the workflow, its status, who started it and when it started and ended, and links to the run.
- **Run view.** Status, the inputs given (by their label), and each step execution in the order it ran: step name, status, the answer (`Any` shown as such), the structured output as collapsed pretty JSON, and a link to the step's own session (`/?session=<id>`; a session that has since been deleted shows the session page's own not-found, because the run only keeps the id). *Cancel run* (confirmed, only with `Workflows: Run`) shows while the run is pending or running. The view re-reads the run every 3 seconds while it is pending or running, and stops when it is final or the view is destroyed. A poll tick is skipped while a read is pending, only the newest read's answer is applied (a slow older one never overwrites a newer final state), and opening another run resets the view and drops a late answer for the old one.
- **Run graph (IMM-3174).** Above the executions list the run view draws the run's own snapshot (`WorkflowRunGraph.svelte`), read-only, on the editor's Svelte Flow cards, Start node and link edge (`WorkflowStepNode`, `WorkflowStartNode`, `WorkflowLinkEdge`, with `canManage` false), so editing or deleting the workflow never changes a past run's picture. The snapshot carries no card positions, so the steps are placed by `autoLayout`, the editor's layout for unplaced steps. State is worked out by the pure `deriveRunGraph` in `ui/src/lib/workflowRunState.ts` from the run read alone: a step is *Not started* (no execution, run still live), *Not reached* (no execution, run ended), *Running* (latest execution pending or running, animated unless `prefers-reduced-motion`), *Done* with its chosen answer, *Failed* with its reason, or *Cancelled*; a step that ran more than once shows `×N` and the state of its latest execution. A link is highlighted when the run followed it (the chosen answer's link, else Any's, and the next execution is its target), dimmed when its step finished and the run went elsewhere or the run ended, and plain while its step has not decided. Each executed card links to the session of its latest execution. The graph pans and zooms by pointer, with zoom and fit buttons; the executions list below it stays the keyboard and screen-reader path. No API change. Updates are the existing 3 second poll of the run route while the run is pending or running (the listing stream is not used for the run page). IMM-3169 extends this for parallel branches and child runs. Tests: `workflowRunState.test.ts`, `WorkflowRunGraph.test.ts`.
- **Parallel branches and kinds in the run graph (IMM-3169).** The run graph draws each kind with its own card. Several steps may run at once: a step takes the state of its own latest execution, so a split shows every branch step as running together, and a line *N steps running in parallel: A, B.* appears above the graph when two or more are live (`deriveRunGraph(...).running`). A finished step takes **every** link of its chosen answer (or of Any), so a split's links are all highlighted once their targets have run, and stay open until then. A step inside a split carries a *Branch k of n* tag, worked out from the snapshot's links alone (`branchLabels`: an output with several step links starts a branch at each target in snapshot order, and a branch ends at a join; nested splits take the innermost).
- **Child runs, for-each items and branch names in the run view (IMM-3181).** The run read's `children` and each execution's `branch`, `step_kind` and `output` are now drawn. *Graph:* a sub-workflow card shows its child run (workflow name, status) and an *Open run* link; a for-each card shows *n of m done, f failed, s skipped* and how many are running (before the step finishes the total is the runs started so far, and the line says *so far*); a join that has not run says *Waiting for k of n branches*. The branch tag is the run read's path in words (`ui/src/lib/workflowBranch.ts`: `9.0` is *Branch 1 of Review* where Review is the step that ran as execution 9, `4.1/9.0` is *Branch 1 of Review in branch 2 of Plan*; the session stream has no run read and says *split 10*) once the step has run, and the snapshot-derived *Branch k of n* before. All of it is derived by `deriveRunGraph` (`ui/src/lib/workflowRunState.ts`) from the run read; a child is matched to the latest execution of its step by `parent_step_execution_id`, and a for-each's list merges its children with the step's stored output (which alone has the skipped items). *Run page:* under a sub-workflow or for-each execution in the Steps list, a link to the child run or an expandable list of items (`WorkflowRunItems.svelte`: status and an *Open run* link each, none for a skipped item). A child run's page opens with a breadcrumb (`WorkflowRunBreadcrumb.svelte`): Runs, then each ancestor from the top run down, then this run; it reads the ancestors through their `parent_run_id`, at most 5 reads. The page polls as before, so a child's status updates when the parent's run is re-read (the child's own page polls itself). *Sessions lists:* a child run's step sessions group under the TOP run's line, not as their own workflow lines. `SessionWorkflowRun` now carries the top run as `run_id`, `workflow_name` and `status`, plus `step_run_id` and `step_workflow_name` (set only when the step ran in a child run) and `at` (when the step started, which orders a whole tree under the line, since `seq` counts per run); the rows of a child run show *Workflow: step*. The notice lines in a session stream name the branch the same way. No new route. Tests: `workflowRunState.test.ts`, `workflowBranch.test.ts`, `WorkflowRunGraph.test.ts`, `WorkflowRunView.test.ts`, `workflowSessionGroups.test.ts`, `WorkflowNotice.test.ts`.
- **Authoring.** The workflow page has an **Inputs** section (`WorkflowInputs.svelte`): a Workflow Manager adds, edits and removes inputs (name, label, required, description) and *Save inputs* sends the whole list in one `PATCH`; everyone else reads the list. The graph editor's prompt dialog has a *Profile (optional)* field beside Skill, as the list editor does.
- Targets are 44px and the layout is one column, so it works at 390px. Tests: `ProjectWorkflows.test.ts`, `WorkflowInputs.test.ts`, the Workflows tab block of `ui/src/routes/projects/[slug]/page.test.ts`.

### What the engine must do (IMM-3035)

These are the facts the engine inherits from this story:

- **A pending run is recovered only once the engine's boot scan exists.** The API tells the runner after the write and only logs a failure, so a run whose `Start` was lost (a crash between the write and the call) stays `pending` until the engine, at startup, lists the `pending` and `running` runs (`workflow_runs_open`) and picks them up. `WorkflowEngine.Begin` is that scan (see *The engine*).
- **Do not use the request's context.** `Start` and `Cancel` are handed the request context, which ends with the request; the engine must run on its own context.
- **Set `status` and `finished_at` together.** A CHECK (`workflow_runs_final_check`) allows a final status (`finished`, `failed`, `cancelled`) only with `finished_at`, and `finished_at` only with a final status.
- **An absent optional input is the empty string.** A run keeps only the values it was given, so substituting `{{name}}` for a declared optional input that was not supplied gives `""`. A required one is always present and not blank.
- **An answer's `condition` that is absent means none.** (Answer conditions are IMM-3037's: a snapshot written without one has no condition on any answer.)
- **Check `AgentMessages: Create` for the starter.** Start checks only `Workflows: Run`; the engine runs the step as a session for the person who started it (`started_by`) and should check that they may send messages in the project (`docs/roles.md`).

## The engine (IMM-3035)

`server/workflow_engine.go` (`WorkflowEngine`) implements `WorkflowRunner` and replaces the no-op in `cmd/huddle-go/wiring.go`. `hub.go` calls `Begin` with the server's context right after the sessions start (so their startup sweep has already marked the last server's runs interrupted). `Begin` lists the `pending` and `running` runs (`ListOpenWorkflowRuns`) and works each. `Start` and `Cancel` use only the run id: the goroutines run on the context `Begin` was given, never the request's, and a server shutdown ends them without writing anything, so the next `Begin` resumes them. `Start` before `Begin` returns an error (logged by the API; the scan picks the run up).

**One step, one session.** For each step the engine stores an execution row (`workflow_run_steps`) whose `session_id` it chooses first, then starts a **new session** with that id in the run's project, created as `started_by` through the same checks and resolutions a create makes (`SessionStepRunner`, `server/workflow_sessions.go`: provider and model, image, secrets, egress, mounts, instructions). The session is single-reply, so it stops when its one turn does, and the engine reads the answer from the stored first message. Starting is idempotent on the session id, so after a restart a step whose session exists is **awaited, not restarted**; one whose crash came before the session was created is started with the same id. If a restart interrupted a session before it answered, the step (and so the run) fails with that reason: a step is never run in a second session.

**In the sessions lists (IMM-3173).** A step session is an ordinary session in the project's sessions list and in the Sessions pane (the Activity listing), with one addition: when the caller holds `WorkflowRuns: Read` in the session's project, the row carries `workflow_run` (`run_id`, `workflow_name`, `status`, `step_name`, `seq`), read for the page in one batched query through `workflow_run_steps_session`. The lists then group a run's step sessions under one line, `<workflow name> - <status>`, that links to the run's page (the project's Workflows tab with `run=<id>`), the steps indented beneath it in run order. The run's status follows the lists' own refresh: the engine's notices wake the listing streams. A caller without `WorkflowRuns: Read`, or a project token, gets no `workflow_run` and sees ordinary rows, so the workflow's name is not disclosed.

**Permissions.** Before **each new step** the engine checks that `started_by` still holds `Workflows: Run` and `AgentMessages: Create` in the project; if not the run fails with a message naming the permission and the step, and nothing is started. Permission mode is the project's effective default, as for any session, so a step that needs a tool approval waits for a person to answer it, visible to everyone who reads the project's runs.

**Profile and skill.** `profile` is resolved by name through the project's effective profiles (project, organization, install) and stored with the session in one statement (`CreateProfiledSession`), as a dispatched child's is, so a resume reapplies it. A profile with a model sets provider and model, else the project default applies. "The project default" here is what a session the starter created by hand would get: with the starter's personal setting "Launch my sessions on my subscription by default" on, an active default subscription and a project that allows Anthropic, the step runs on the starter's subscription (IMM-3175), because the engine passes the starter's id to the resolution rather than reading it from a request. A profile that names a model keeps the profile's provider. A project default cannot itself be a subscription: a subscription belongs to one user and a project default applies to everyone who starts a session there (see `docs/subscriptions.md`). `skill` is checked against the project's resolved skills and named in the prompt. A profiled session is offered no skills (`launchSkillsOf`), so **a step with both a profile and a skill fails the run** with that reason instead of running without the skill.

**The prompt** is the step's prompt with each `{{name}}` of a declared input replaced in one pass (an input not supplied is `""`; a value containing `{{...}}` is not expanded again; an undeclared placeholder is left as written), a `{{steps.<step>.output.<field>}}` (or `.answer`) read from the latest finished execution of that step the branch can see (ADR 0005 5.6; a path that leads nowhere is `""`, a list or object is compact JSON, an undeclared plain name is left as written), then the earlier executions' name, answer and structured output (never their logs; a loop sees its earlier rounds), then the answers with their conditions (none when absent) and `Any`. The session is asked for structured output with a schema whose `answer` is an enum of the labels plus `Any` and whose optional `output` is an object. The stored `output` is the whole reply object. A reply with no structured output is read as JSON from its text when it is an object.

**Choosing the next step.** The answer is matched by label (exactly, then ignoring case); a missing, non-string or unknown answer is `Any`. The answer's own links win (all of them, in link order), then the step's `Any` links; no link, or an explicit End link, ends the branch (the run, when it is the only one). Two or more links split the branch (*Parallel branches*).

**Limits.** A step that would execute a fourth time (`maxStepExecutions`, 3) as seen from its branch fails the branch (the run, with no split; see *Parallel branches*). A structured output over 65536 bytes by `pg_column_size` (measured with `WorkflowOutputSize`, not the text length: jsonb can be several times larger) fails the step and the run with the size, and nothing is stored. A step session that fails, stops or is deleted before answering fails the run with its error.

**Ending.** The run's `status` and `finished_at` are always written together, only while the run is still open (`FinishWorkflowRun` is a no-op on a cancelled run). **Cancel** stops the session of **every** open execution (a run with parallel branches has several), marks the open executions and the run `cancelled`, and the goroutine ends; a cancel for a run this server is not working on is cleaned up in place. A failure of the engine itself (a database error) fails the run with `the engine could not continue`.

Overlapping servers (a rolling update overlaps even at one replica) can both resume a run: a `StartStep` whose create loses to the other server's on the session's primary key counts as started and is awaited, and `AwaitStep` re-reads the messages once before calling a stopped session unanswered, since a single-reply session stops right after its turn completes. Two engines can still both walk one run, writing the same rows idempotently; a real lease (`claimed_by` plus a heartbeat on the run) is a follow-up. The recheck before each step also needs `AgentConversations: Create`, and the earlier outputs in a prompt are capped at 64 KB (oldest dropped with a marker) and fenced with more backticks than the content holds.

Not done: no wall-clock limit on a step, no per-install cap on concurrent runs, and a crash between choosing a session id and creating the session leaves no orphan (the id is reused).

## Parallel branches (IMM-3165)

Built on ADR 0005 sections 4.3, 5.1, 5.2, 5.5, 5.6 and 7 (`server/workflow_branches.go`; migration 000120 adds `workflow_run_steps.branch` and `step_kind`).

**Branches.** A run is a tree of branches. The root branch is `""`. When a finished step's output follows two or more links (its chosen answer's links, else Any's; End links are no link) its branch **splits**: it opens one child branch per link, in link order (the target's position, then link id), and waits. A split at execution `seq` 9 opens `9.0`, `9.1`, ...; inside branch `4.1` they are `4.1/9.0`, `4.1/9.1`. Every execution row stores its `branch` and `step_kind` (copied from the snapshot; `GET .../workflow-runs/{id}` returns both on each step). Branches run **concurrently**: one goroutine per run owns every decision and write (so `seq` stays unique with no lock), and each prompt step in flight has a helper goroutine that starts and awaits its session. `seq` is the order executions began in; branch children begin in link order.

**The join.** A branch whose next step is a join stops there and waits (a branch with no parent, the root, passes through at once). When every child of a split has **settled** (waiting at a join, ended, or failed) and at least one waits, the join runs **once, in the parent branch**, with no session: its row is stored already finished, with output `{answer: "Any", output: {branches: [{branch, step, status, answer, output}]}}` in branch order (over 64 KiB the per-branch outputs are dropped and `truncated` is set), and the parent carries on from the join's Any links. A branch that ends before the join does not contribute. If waiting branches of one split sit at two different joins the parent fails ("the branches of one split meet at different joins"). A split with no join ends its parent branch when every child has ended. The run ends when the root branch ends.

**Failure (owner decision D3).** A failed step fails its branch only. The siblings carry on, including starting their next steps, until they settle; then the join (or, with no join, the split) fails the parent branch. The join's row is stored `failed` with every branch's result in its output and the failures in its `error`. The failure climbs split by split, and the run fails when the root branch fails; its `error` names each failed branch (`branch 0.1: step "C" failed: boom`). With no split a failed step fails the run exactly as before. A step that fails for a reason of the engine's own (a database error) stops the whole run: every open session is stopped and the open rows are closed `cancelled`.

**Visibility and the loop cap.** An execution sees those of its own branch, its ancestors, and the branches already joined into them (a closed split), never a sibling still running. The loop cap (3 executions of a step) counts only what the branch can see, so the same step in four sibling branches runs four times without failing; a step about to run a fourth time fails its branch. Prior outputs in a prompt are the visible finished prompt steps (a join's output is left out: its branches' outputs are visible themselves).

**Cancel** stops the session of every open execution, not only the last, and closes the open rows.

**Restart.** `Begin` resumes every open run and each rebuilds its branches **from the rows alone**: the rows are replayed in `seq` order through the same transitions the live walk makes (a finished step follows its links, a join row closes its split, a failed row fails its branch); a step still `running` is awaited again through its session id (never started twice); branches that have no row yet begin; a split whose children have all settled runs its join (or ends). An insert that loses on `(run_id, seq)` while the run is open means another engine took that seq: the engine re-reads the rows and rebuilds (200 ms apart). Only losses in a row count: if an attempt finds more rows than the one before, the other engine is making progress and the count starts again. After 5 losses in a row with no new row, the engine **leaves the run alone**: it stops its own goroutines, logs a warning, and neither stops sessions, closes rows nor marks the run failed, so the other engine's work is untouched (a restart's `Begin` resumes the run if nobody is walking it). Sessions are stopped on an engine error only when the error is the engine's own.

**Notices.** `workflow_step_started` and `workflow_step_answered` carry the `branch` (absent in the root branch) and say it in their text; an answered notice names every next step (`next_step` is `B, C` after a split) and says "the branch ends" for a branch that ends. A join has no session, so it has no notices; the run's end notice goes to the session of the last execution that has one.

**Caps.** At most 8 prompt sessions run at once in a run (ADR 6.3): a split that would pass it queues the extra branches, which begin in link order as slots free. Since IMM-3166 the cap is the whole run tree's (*Sub-workflow steps and child runs*). A run may have at most 100 branches: a split that would pass it fails its own branch with the reason. A join's output lists only the branches that waited at it or failed; one that ended early does not contribute.

Tests: `server/workflow_branches_test.go` (in memory: concurrency, join, early end, failure rule, nesting, visibility, loop cap, cancel, restart, lost seq, notices) and `workflow_branches_db_test.go` (join, failure rule, cancel and restart over Postgres).

## Sub-workflow steps and child runs (IMM-3166)

Built on ADR 0005 sections 5.3 to 5.5, 6.3 to 6.5 and 7 (`server/workflow_childruns.go`; migration 000122). A `sub_workflow` step starts a **child run** of the workflow it calls and waits for it.

- **The child is an ordinary run** (`workflow_runs`): same project, `started_by` the top run's starter, walked by its own goroutine. New columns: `parent_run_id`, `parent_step_execution_id`, `root_run_id` (the top run), `depth` (0 to 5), `item_index` (0 for a sub-workflow) and `output`. `UNIQUE (parent_step_execution_id, item_index)` makes creation idempotent: the insert is `ON CONFLICT DO NOTHING` followed by a read, so a restart never makes a second child.
- **Snapshot.** The child's snapshot is the callee's entry of the TOP run's `called` map (D6); its own calls resolve through the top run's map by `root_run_id`. Nothing in the tree reads the live tables after the start, so a callee edited or deleted mid-run still runs as it was.
- **Mapping.** Each `input_map` value is rendered with the shared resolver (`workflow_templates.go`): `{{name}}` reads the calling run's inputs, `{{steps.<step>.<path>}}` the latest finished execution of that step the branch can see. The values then go through the start route's input rules; an undeclared input, a missing required one or a value over 10000 characters fails the step. A step name two steps share as a slug fails the step if the mapping refers to it.
- **Result.** The step's execution is a row of its own (`step_kind` `sub_workflow`, no session) that stays `running` while the child runs. When the child finishes its output is `{answer, output, run_id}`: the child's last answer label, its final output, and its id. A run's final output (`workflow_runs.output`) is `{answer, output}`: the workflow's declared outputs when it has any (see Workflow outputs, IMM-3177), else the answer and output object of its last finished execution. The label is matched against the step's declared answers like a prompt step's (D9): no match is Any. A failed or cancelled child fails the step, naming the workflow and the child's run id.
- **Recursion and caps.** A workflow may call itself. A sub-workflow step in a run at depth 5 fails its branch ("workflow X would run 6 levels deep; runs nest at most 5 deep"); a tree may start at most 200 child runs (the 201st fails its branch). At most 8 prompt sessions run at once in the whole tree (an in-memory semaphore keyed by the top run); a waiting sub-workflow step holds no slot, so the caps cannot deadlock. A step that finds the tree's slots taken waits and is woken when one frees or a run ends.
- **Permission.** Before a sub-workflow step starts and before every step of every run in the tree, the engine checks that the starter still holds `Workflows: Run`, `AgentMessages: Create` and `AgentConversations: Create`; a failed check fails that branch.
- **Waiting.** The parent waits on an in-process signal sent when any run ends, with a 15 second poll as a backstop.
- **Cancel.** Cancelling the top run cancels every open run under it, at every depth, with their open steps, in the same transaction; the engine then stops each goroutine and the session of every open step. Cancelling a child run directly is 409 ("cancel the run that started it").
- **Restart.** `Begin` resumes every open run, children included. A parent rebuilds from its rows: a running sub-workflow row is awaited through its child, found by (execution, 0) or created if the crash came first.
- **API.** The runs list shows top runs only. A run carries `parent_run_id`, `parent_step_execution_id`, `root_run_id`, `depth` and `item_index`; the run read also returns `children` (id, workflow, status, error, `parent_step_execution_id`, `item_index`, depth) and `output`. The UI draws the links in IMM-3181.

Tests: `server/workflow_childruns_test.go` (in memory: success, failure, answer branching, recursion depth cap, child cap, tree session cap, cancel cascade, restart in flight and before creation, idempotent creation, permission, mapping) and `workflow_childruns_db_test.go` (the same over Postgres, the table's CHECKs, the 409 and the list).


## Workflow outputs (IMM-3177)

Built on ADR 0005 section 4.6 and D12 (`server/workflow_outputs.go`; migration 000124 adds `workflows.outputs jsonb NOT NULL DEFAULT '[]'`, an array of at most 64 KiB). A workflow declares **named outputs**, each taken from one field of one of its steps. They are what a run hands back and what a workflow that calls this one as a step reads.

Each output is `{name, label, description, from, type, fields?}`:

- `name`: `[a-z][a-z0-9_]*`, at most 40 characters, unique in the workflow. A caller reads it as `{{steps.<step>.output.<name>}}`. `label`: 1 to 100 characters. `description`: at most 500. At most 20 outputs; NUL is 422.
- `from` is a path the form builds, never typed: `steps.<step>.output.<field>` for a field a prompt step declares (IMM-3176), for an output a sub-workflow step's callee declares, or for a for-each step's counts (`count`, `finished`, `failed`, `skipped`); or `steps.<step>.answer` for the answer a step chose. A step with free output offers only its answer: declare the fields to pick inside it. A step whose name another step shares cannot be chosen.
- `type` is the source field's type (`text`, `number`, `yes_no`, `text_list`, `object_list`, with `fields` for the last). The server fills it in on save. A client may send the type its form showed: a different one is 422 (a form that is out of date), so a caller never sees a type the callee did not mean. It is stored with the output because a caller reads it without the callee's steps.

**Saving.** `PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}` takes `outputs` (the whole new list, like `inputs`; omitted keeps, `null` is 422, `[]` clears) and checks it against the workflow's steps as they are now: an unknown step, an unknown field and a type mismatch are 422 naming the output. There is no new route, so a personal token with `manage_workflows` reaches it as it reaches the rest of the PATCH. Create takes none (a new workflow has no steps).

**Advice.** The links read's validation gains the non-blocking kind `missing_output_source`: an output whose step or field has been deleted or renamed, or whose source has changed type since it was saved. Deleting a step never breaks a save or blocks a run; the output is null until it is chosen again. (A step rename does not rewrite outputs yet; ADR 0005 plans one.)

**At run end.** The snapshot carries `outputs`. When the root branch ends, the engine resolves each output from the executions the root branch can see (its own, and the branches joined into it; never a branch that ended without joining), taking the latest finished execution of the step (a step that two joined branches both ran gives its latest by `seq`), and stores `{answer, output: {<name>: <value>}}` in `workflow_runs.output`. An output whose step never ran, such as one on a branch not taken, is JSON null: absent, never an error. `answer` is the last finished execution's answer. A workflow that declares none keeps IMM-3166's stopgap (the last finished execution's `{answer, output}`). Over the 64 KiB cap the values are dropped and `truncated` is set. The resolution happens in the walk (`rememberFinalOutput`) so it uses the same visibility as templates, and is deterministic from the rows after a restart.

**Callers.** A sub-workflow step's stored output is `{answer, output, run_id}` with `output` the child's declared outputs, so later steps use `{{steps.<step>.output.<name>}}` and the form's source menu offers the callee's outputs with their types. The graph check types a path into a callee's outputs from the callee's stored declaration, on the editor's read and on a run's snapshot alike: a step that reads `steps.<call>.output.<name>` for an output the callee no longer declares gets `unknown_field`, and a for-each list path that names a callee output that is not a list gets `not_a_list` (non-blocking).

**UI.** The workflow page has an Outputs section beside Inputs (`WorkflowOutputs.svelte`): a label, a menu of the steps' fields and answers grouped by step and typed, and an optional description. The run page shows the values of the declared outputs under Inputs, saying "No value" for one whose step did not run, and "too large to store" when the 64 KiB cap dropped the values. The form flags a row with no source and disables Save until it is fixed, lets the name be edited (validated), and re-reads the steps when a menu is opened.

Tests: `server/workflow_outputs_test.go` (save checks, the advice, resolution at run end including a branch that never ran, a sub-workflow caller, the route over the in-memory store), `TestWorkflowOutputsOverPostgres` in `server/workflows_db_test.go`, and `WorkflowOutputs.test.ts` and `ProjectWorkflows.test.ts` in the UI.

## For-each steps (IMM-3167)

A for-each step runs the workflow it calls once per item of a list an earlier step produced (ADR 0005 6.2 to 6.4, owner decisions D2, D7, D10). The code is `server/workflow_foreach.go`; it reuses the child run creation of the sub-workflow step (`childRunAt`, idempotent on `(parent_step_execution_id, item_index)`).

- **The list.** `list_path` (a bare path such as `steps.split.output.issue_ids`) is resolved with the same resolver and visibility as a template. It must be a JSON array, else the step fails (`steps.split.output.issue_ids is not a list`). An empty list finishes the step at once with no child runs.
- **The item.** Each item becomes a child run of the callee, from the callee's entry of the top run's snapshot, with the step's `input_map` rendered once per item: `{{item}}` (a text item, or an object as JSON), `{{item.<field>}}` and `{{item_index}}` (from 0), plus the calling run's inputs and earlier steps' outputs. Every item's inputs are worked out and checked (the callee's declared inputs, as for a sub-workflow) **before** any child starts, so a mapping that does not fit fails the step with no child created.
- **Order and concurrency.** At most `concurrency` (1 to 4, default 1) children run at once. They are created in list order as slots free, so at concurrency 1 item k+1 starts only after item k's run ended: a strict burn-down. Above 1 the items run in parallel and dependencies between them are not respected.
- **Failure (D7).** When a child fails (or is cancelled) no further item is started; the running ones finish and the rest are recorded `skipped`. Then the step fails, and its execution's output still holds every item's result. The step's error names each failed item and its run.
- **The result.** The stored output is `{answer: "Any", output: {items, count, finished, failed, skipped}}`; `items` is in item order, each `{index, run_id, status, answer, output}` with `status` `finished`, `failed`, `cancelled` or `skipped` and `output` the child's final output object (absent on skipped). A cancelled child counts as failed. Over 64 KiB the per-item outputs are dropped and `truncated` is set. The step has the implicit Any output only, so its link is followed on success; a failed for-each fails its branch like any step.
- **Caps.** 50 items per for-each (the step fails before any child starts), 200 child runs per run tree (checked for the whole list before the first child: a list that does not fit fails the step), depth 5 (a for-each in a run at depth 5 fails with the depth message), 8 prompt sessions per run tree. A waiting for-each holds no session slot, so the caps cannot deadlock.
- **Restart.** The step's execution stays `running` while its children run, with no session. After a restart the engine finds each item's child by `(execution, item_index)`, awaits the ones that exist (starting any still open) and creates only the missing items; a finished child is not run again.
- **Cancel.** Cancelling the top run cascades over the whole tree, as for sub-workflows. When a run ends in any state other than finished the engine also cancels every child run still open, so none is orphaned.
- **Recursion.** A for-each inside a callee, including one that calls its own workflow, works as a sub-workflow does: the called map is the top run's, read once per walk.

## Progress in the session stream (IMM-3093)

A run has no session of its own: each step is its own session (see *One step, one session*), so a person watching a run watches the step sessions, and the run view links to each. The engine stores structured **notices** in those sessions' streams (`server/workflow_notices.go`), through the same `notice` event kind goal notices use (`SessionNotice`, with an optional `workflow` object), so no new event kind, route or OpenAPI schema was needed:

| code | stored in | when | `workflow` fields |
|---|---|---|---|
| `workflow_run_started` | the first step's session | before the session starts | `workflow`, `inputs` (`{label, value}`, only those given, each value cut to 500 characters) |
| `workflow_step_started` | the step's session | before it starts | `step`, `step_number` (the step's position in the definition + 1), `step_count` |
| `workflow_step_answered` | the step's session | when its answer is chosen | `step`, `answer` (`Any` when none, cut to 500 characters), `next_step` (absent when the run ends) |
| `workflow_run_finished` | the session of the last step the run began (the step that failed or was cancelled, or the one that ended the run) | after the run's end is recorded | `workflow`, `outcome` (`finished`, `failed` or `cancelled`), `steps_run`, `reason` (failed and cancelled only, cut to 500 characters) |

The two start notices go in `StepLaunch.Notices` and are stored by `StartStep` after the session row exists and before its run launches, so a restart that finds the session does not store them twice. The other two go through the optional `StepNoticer` interface (`SessionStepRunner.NoticeStep`), which uses the live run when there is one, as goal notices do. Every notice is stored with a context that survives cancellation (`context.WithoutCancel`), so a cancel or a shutdown still stores its own.

The completion notice is written after the engine has recorded the run's end, and only by the engine whose record took effect (a run already cancelled is not overwritten). A failed run says why in `reason`; a cancelled run says `cancelled`. A run that ended before any step began (a cancel before the first step, or a snapshot that cannot be read) has no step session, so it has no completion notice.

"Step N of M" is the step's position in the definition, not a count of executions: a loop that re-enters step 2 of 5 shows "Step 2 of 5" again, in the new execution's session.

Notices are best effort and are not part of the run's own transaction. A crash between a step finishing (or the run ending) and its notice write can lose that notice; it cannot duplicate one, because a restart finds the finished step or the closed run and does not write it again.

Notice text, run inputs, answers and reasons pass through the session's secret scrubbing (the provider credential and the project's secrets) before they are stored.

The UI (`ui/src/lib/components/sessions/WorkflowNotice.svelte`, picked by `workflowNoticeOf` in `SessionStream`) renders them as a step header ("Step 2 of 5: Build"), a branch line ("Answer: Looks fine, next: Build") and a run card for start (with the inputs) and for completion. They are notices, not tool calls, so `streamRuns` never folds them. Ordinary sessions have no such notice and render as before.

## YAML format, version 1 (IMM-3081, part of IMM-3080)

A workflow can be written as a YAML file: to keep it in git, copy it between organizations, or write it by hand or by an agent. This is the format and its checks (`server/workflow_yaml.go`, pure Go, no HTTP or database). The export and import routes (IMM-3082, below) and the buttons (IMM-3083) build on it. `ExportWorkflowYAML` turns a workflow read from the store into bytes; `ImportWorkflowYAML` turns bytes into a validated `WorkflowDoc`, or a list of `Problem`s, each with a YAML path (`steps[2].answers[0].next[1]`) and, where known, a line.

```yaml
version: 1
name: Issue flow
description: ...
inputs:                          # the declared inputs, same fields as the API
  - {name: issue, label: Issue, required: true, description: ...}
steps:
  - key: assess_size             # stable key; never a database id
    name: Assess size
    prompt: ...
    skill: issue-flow            # optional, by name
    profile: coder               # optional, by name
    canvas: {x: 120, y: 80}      # optional; both numbers
    answers:
      - key: split
        label: Split
        condition: ...
        next: fan_out            # one step key
      - key: fine
        label: Fine as is
        next: [build, docs]      # a list: a parallel split
    next: wait                   # the implicit Any output
  - key: fan_out
    name: Fan out
    kind: for_each               # prompt (absent), join, sub_workflow, for_each, approval
    workflow: Issue flow         # the called workflow BY NAME
    list: steps.assess_size.output.children
    concurrency: 2               # 1 to 4, default 1
    inputs:                      # the step's input map
      issue: "{{item.identifier}}"
```

- **Keys** are lowercase letters, digits and underscores (the step-slug rule), unique among steps; an answer key is unique in its step. The exporter uses the step name's slug (so keys match `steps.<step>` paths) and the answer label's slug, with `_2`, `_3` added on a clash.
- **`next`** is a key or a list of keys, on an answer and on the step (the Any output). Absent is no link; `next: []` is an explicit End link. At most 10 keys, none twice, each the key of a step.
- **`workflow`** is a name. The package keeps it; the import route resolves it in the importing organization (or the workflow itself, for a recursive call). Not resolved here, so a name with no match is the route's 400 (see *Export and import routes*).
- **Not in the file**: ids, created and updated by and at, run history, pod limits. A prompt step's `kind` and a for-each `concurrency` of 1 are left out on export and filled in on import.
- **Version stays 1.** Additions are optional fields. Decoding is strict: an unknown field is a problem at its path, so a server that does not know a field refuses the file instead of dropping it.
- **Checks** call the handlers' own functions (`cleanStepName`, `cleanStepPrompt`, `cleanStepAnswers`, `cleanWorkflowInputs`, `cleanInputMap`, `cleanListPath`, `checkKindFields`, `stepKinds`, `maxCanvas`, `maxLinksPerOutput`), so the limits and the which-kind-has-which-field rules are the API's. All problems are returned at once. The file is at most 1 MiB (also the route's body limit, so the same cap holds at the API).
- **`output_fields`** (IMM-3082, from IMM-3176) on a prompt step lists its declared structured output: `name`, `label`, `type` (text, number, yes_no, text_list, object_list), optional `description`, and for object_list the `fields` of its objects (same keys, no further list of objects). It is checked by `cleanOutputFields`, which names the field that is wrong; the problem is at `steps[i].output_fields`. On a step of another kind it is a problem.
- **Groups, outputs and gates (IMM-3171)** are optional parts, so a file from before them keeps its meaning and the version stays 1. A reader from before them refuses a file that uses them (an unknown field), it never drops them quietly.

```yaml
outputs:                         # the workflow's declared outputs (IMM-3177)
  - name: children               # a lowercase letter, then lowercase letters, digits, underscores
    label: Children
    description: ...             # optional
    from: steps.assess_size.output.children   # or steps.<step>.answer
    type: text_list              # optional; when given it must be the source's type
  - name: tasks
    label: Tasks
    from: steps.assess_size.output.tasks
    type: object_list
    fields:                      # optional; must equal the source's own fields
      - {name: title, label: Title, type: text}
groups:                          # visual step groups (IMM-3170)
  - key: planning                # a key, so steps can name the group
    label: Planning
    color: blue                  # optional; gray when absent (and left out on export)
steps:
  - key: assess_size
    group: planning              # the key of a group; absent is no group
  - key: review
    name: Review
    kind: approval               # a gate: prompt is its message
    prompt: Please look at {{ steps.assess_size.output.summary }}.
    show:                        # up to 10 earlier outputs shown beside the message
      - steps.assess_size.output.summary
    answers: [...]               # as any step; output_fields are the values the person may fill in
```

  - **Gate settings** were already carried: `kind: approval`, `prompt` (the message), `show` (`show_outputs`), `answers` with conditions and links, and `output_fields`. Nothing else of a gate is stored.
  - **Group keys** are the slug of the label (`_2`, `_3` on a clash). Groups are exported in the store's order and imported in file order, so the order survives. A step names at most one group; a name that is not a group's key is a problem at `steps[i].group`. The checks are the group routes' (`cleanGroupLabel`, `cleanGroupColor`, `maxWorkflowGroups`: at most 50, problem at `groups`).
  - **Outputs** are checked as `PATCH .../workflows/{id}` checks them, by `cleanWorkflowOutputs`, one at a time so each problem has a path (`outputs[i].name`, `.label`, `.from`, `.type`, `.fields`): at most 20, unique names, a source that exists (a declared field of a prompt step, an approval gate's answer or comment, a for-each count, a called workflow's declared output). The `from` names a step by the slug of its NAME (`steps.assess_size...`), as the route does, not by the file's `key`. The type and the fields of an object list come from the source, so a file may leave them out.
  - **Stale outputs are left out of an export.** An output whose source step or field is gone, or whose source changed type (the `missing_output_source` advice), would be refused on import, so the export omits it and every export re-imports. A source in a called workflow's output cannot be judged at export and is kept.
  - **Called workflows' outputs** can be checked only once the importing organization resolves the callee. The format alone accepts an output taken from a called workflow's field; the import route then checks it against what that workflow declares today, and refuses the file when it is gone or of another type. A self-call offers the file's own outputs that do not depend on a self-call.
  - **Import is all or nothing.** Groups are written before the steps (a step's `group_id` is a composite foreign key), in the same transaction as everything else. The imported workflow and its copies never share a group.
  - **Export is deterministic**: groups, outputs and steps are written in a fixed order, so export, import and export again is byte for byte the same file (but for the name of a copy).

### Export and import routes (IMM-3082)

- `GET /api/v1/orgs/{orgID}/workflows/{workflowID}/export` answers `application/yaml` with `Content-Disposition: attachment; filename=<slug>.yaml` (the slug is the workflow name written as a key, `workflow` when empty). Needs `Workflows: Read`. A workflow of another organization is 404.
- `POST /api/v1/orgs/{orgID}/workflows/import` takes the YAML as the request body (`Content-Type: application/yaml`, at most 1 MiB, the server's body limit) and creates a NEW workflow: 201 with the workflow as `POST .../workflows` returns it. Needs `Workflows: Create`. There is no update in place.
- **Refusal.** An invalid file is 400 with a problem body: `detail` says how many problems, and `errors` lists each as `{location, message}`, the location being `body.` plus the YAML path (`body.steps[2].answers[0].next[1]`; `body` alone for the document), the message ending in `(line N)` where a line is known. The format's checks (above) come first; then the called workflows are resolved, and the outputs taken from them are checked. After that plan, each prompt step's reply schema is built as create and PATCH build it, and one over the 64 KiB `output_schema` limit is a problem at `steps[i].output_fields` whose message names the step (IMM-3198). Nothing is written.
- **Called workflows** (`workflow:` of a `sub_workflow` or `for_each` step) are found by name, ignoring case, among the organization's workflows. The name the file itself carries means the NEW workflow, a self-call (ADR 0005 D14), even when the new workflow is renamed for a clash. Any other name that is not a workflow of the organization is a problem at `steps[i].workflow`. Graph advice (a mapped input the callee does not declare, a missing exit) is not checked on import: read it from `GET .../links` as for any workflow.
- **One transaction.** The workflow, its steps in file order, their answers, links (including parallel links and the explicit End), declared inputs, kinds and kind fields, and canvas places are written together; a failure leaves nothing. A step without `canvas` has no stored place, so the editor lays it out. The importing person is `created_by`.
- **Name clash.** A name the organization already has (ignoring case) gets ` (2)`, ` (3)` and so on, the base cut so the whole stays within 100 characters. Two imports at once that choose the same suffix: the loser chooses again, three times, then 409.
- **Personal tokens.** A personal token with `manage_workflows` (IMM-3079) reaches both routes, decided as its user. No project, organization or install token does.
- Export then import round-trips every field of the format: the copy exports to the same file but for its name.
- **Buttons (IMM-3083).** The workflow page's **Export YAML** button shows for `Workflows: Read` (`canReadWorkflows`) and saves the export under the server's filename, through a blob and an object URL (`saveFile`, `ui/src/lib/api/workflows.ts`). The organization's Workflows list shows **Import a workflow** for `canManageWorkflows`: it takes a `.yaml` or `.yml` file, refuses one over 1 MiB in the browser before sending (the route's limit), sends the text as `application/yaml`, and opens the new workflow on 201. A 400 lists each problem's path and message and says nothing was written; other refusals are shown as text in the server's words. Tests: `OrgWorkflows.test.ts`, the workflow page's `page.test.ts`, `api/workflows.test.ts`.

## Composition: parallel branches, sub-workflows, for-each and groups (design, IMM-3163)

Designed in `docs/adr/0005-workflow-composition.md` (epic IMM-3162). The ADR is the authority; this is the short form. **Built so far (IMM-3164, IMM-3165, IMM-3176):** the schema, step and link routes, snapshot, template parser and graph warnings for step kinds, `call_workflow_id`, `input_map`, `list_path`, `concurrency` and parallel links (*Step kinds* and *Links* above), and declared step outputs with their engine check and editor (*Declared step outputs*). The engine runs join steps and parallel links (IMM-3165, *Parallel branches*); the engine runs sub-workflow steps (IMM-3166) and for-each steps (IMM-3167). Approval gates are built (IMM-3179). Not built: declared workflow outputs.

- **Step kinds.** `workflow_steps.kind` is `prompt` (today's step), `join`, `sub_workflow`, `for_each` or `approval`, fixed at create. Only a prompt step runs a session. A sub-workflow step names a callee in the same organization (`call_workflow_id`, null once the callee is deleted) and maps its inputs (`input_map`); a for-each step also names a list (`list_path`). Answers are refused on join and for-each steps.
- **Parallel links.** One output may link to up to 10 steps, which run as parallel branches. An End link may not share an output with step links. `POST links` still replaces an output's links unless the body says `"add": true`.
- **Join.** A join waits for every branch of the innermost split that reached it; a branch that ends before it does not count. It then runs once in the branch that split. A branch outside any split passes through.
- **Failure (owner decision 3).** A failed step fails its branch; the siblings run until they settle; then the join fails with every branch's result recorded. With no split, a failed step fails the run as today. Cancel cascades to every branch and every child run.
- **Child runs.** A sub-workflow or for-each execution creates ordinary runs with `parent_run_id`, `parent_step_execution_id`, `root_run_id`, `depth` (at most 5) and `item_index`, started as the same person. Every called workflow is snapshotted when the top run starts (owner decision, 2026-12-09), recursively and keyed by workflow id, so an edit or a delete during a run never reaches it; a child's snapshot is copied from the top run's. Cancel on a child run is 409.
- **Templates.** `{{name}}` (an input of the calling run), `{{steps.<step slug>.output.<path>}}` (an earlier step's stored output) and, in a for-each, `{{item}}`, `{{item.<path>}}` and `{{item_index}}`. The list path is a bare path such as `steps.assess_size.output.children` and must be a JSON array.
- **Caps.** After a for-each child fails no further items start (owner decision); running ones finish, the rest are skipped, then the step fails. A for-each's `concurrency` is 1 to 4, default 1 (one item at a time, in list order). 50 items per for-each, 200 child runs per run tree, 8 sessions at once per run tree, depth 5. Recursion is allowed (below).
- **Typed outputs (owner decisions, 2026-12-09).** A prompt step may declare its structured output as named fields of type text, number, yes/no, list of text or list of objects (one level); the engine builds the reply schema from them and fails the step naming a field that does not match. A step without them keeps the free `output` object. A workflow may declare outputs, each taken from one step field, which a sub-workflow or for-each step exposes to later steps (a for-each adds counts).
- **Pickers, not paths.** Input mappings, the for-each list, workflow outputs and prompt placeholders are chosen from pickers filtered by type; the UI writes the stored path. Prompt text keeps typed `{{...}}`, with an Insert value button.
- **Recursion is allowed** (owner decision): a workflow may call itself directly or through others; runs nest at most 5 deep and a run tree starts at most 200 workflows. The worked example: an issue workflow that splits an issue into child issue ids in dependency order, runs itself on each child with concurrency 1 (list order honoured exactly; above 1, dependencies are not respected), and runs the implementation workflow on a ready issue.
- **Approval gate** (owner decision): a step of kind `approval` pauses its branch with status `waiting` and no session, shows a message and chosen earlier outputs, and a person with `Workflows: Run` picks one of its declared answers, with a comment and declared values that become its output (so "Request changes" can loop back with the feedback). Survives restarts, cancel works while waiting, no timeout; notified by a session-stream notice, the run page, and the integration outbox once a notifier is configured.
- **Validation.** New warnings: `missing_workflow`, `no_list_path`, `missing_input` and `undeclared_input` (these stop a run from starting), `join_single_branch`, `join_without_split`, `joins_disagree`, `unknown_step_ref`, `ambiguous_step_ref`, `unknown_field`, `not_a_list`, `missing_output_source`.
- **Groups (owner decision 1).** Visual only: `workflow_step_groups` (a label and a colour) and `workflow_steps.group_id`; the box is drawn around its members and collapsing is kept in the browser. Not in the run snapshot. Built in IMM-3170: see *Step groups* above.
- **Editor library.** Svelte Flow (`@xyflow/svelte` 2.0.3, MIT, peer `svelte ^5.25.0`, about 64 KB gzipped) replaces the hand-built canvas, superseding the "No library" choice in *Canvas graph editor UI* above. The list editor stays the keyboard and screen-reader path for every construct.
