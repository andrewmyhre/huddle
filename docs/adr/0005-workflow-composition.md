# ADR 0005: Workflow composition

Status: Proposed 2026-12-09 (IMM-3163, epic IMM-3162). The owner reviews the pull request. The owner answered the four open questions the same day and added requirements on sequential loops, typed step and workflow outputs, and pickers instead of typed paths (D6 to D14 in section 2; section 11 keeps what was asked).

Every claim about the code was read on `main` at `857f15f35`. Anything not measured is marked **unverified**.

## 1. The problem

A workflow run follows one path: one step at a time, one session per step, the chosen answer's link (or Any's) picks the next step, and an unlinked output ends the run (`docs/workflows.md`, *The engine*). The motivating case is issue-flow: an "Assess size" step may split an issue into child issues, and today a person must start issue-flow by hand once per child. The epic adds four constructs and a library:

- parallel branches that meet at a join;
- a sub-workflow step (run another workflow as a step);
- a for-each step (run a workflow once per item of a list an earlier step produced);
- visual groups on the canvas;
- a maintained graph library for the editor.

## 2. Owner decisions (2026-12-09), kept as given

| | decision |
|---|---|
| D1 | **Groups are visual only.** A labelled, collapsible box on the canvas. No effect on how a run executes. |
| D2 | **Fan-out is driven by a step's output list.** A for-each step runs a chosen workflow once per item of a list an earlier step produced, mapping each item to the sub-workflow's inputs, then joins. |
| D3 | **A failed branch at a join: wait for all, then fail.** Sibling branches and fanned-out child runs run to completion; then the join fails the run with every branch's result recorded. Nothing is cut off mid-commit. |
| D4 | **Run another workflow as a step**, with mapped inputs; its outcome and final output become the step's result. |
| D5 | **Editor library**: a maintained graph library that fits Svelte 5 (no React). Svelte Flow (`@xyflow/svelte`) expected; this ADR confirms it (section 9). It supersedes the "no library" choice in `docs/workflows.md`. |
| D6 | **Called workflows are snapshotted when the run starts** (answer to Q1), recursively through sub-workflow and for-each targets, bounded by the depth cap. An edit made during a run never reaches it, and a target deleted after the start still runs from the snapshot (5.4). |
| D7 | **After a for-each child fails, launch no further items** (answer to Q2): running ones finish, the rest are recorded as `skipped`, then the step fails (7). |
| D8 | **The caps as proposed** (answer to Q3): 50 items, 100 child runs and 8 sessions at once per run tree, depth 3, 10 links per output (6.3). The fixed 4 children at once per for-each was replaced by D10. |
| D9 | **A sub-workflow step may branch on the called workflow's final answer** (answer to Q4), matched by label as a prompt step's answer is (6.4). |
| D10 | **A for-each has a concurrency setting, 1 to 4, default 1.** 1 burns the list down one item at a time, in list order (4.1, 6.3). |
| D11 | **A prompt step declares its structured output** as named, typed fields from a fixed set. The engine builds the agent's output schema from them and validates the reply; a mismatch fails the step naming the field. A step with no declared fields keeps today's free `output` object (4.5). |
| D12 | **A workflow declares named outputs**, each taken from a field of one of its steps, so a sub-workflow or for-each step exposes typed fields to later steps; a for-each exposes the list of child outputs plus counts (4.6, 6.4). |
| D13 | **No typed paths or JSON in the UI.** Input mappings, prompt placeholders and the for-each list are chosen from pickers of the workflow's inputs, earlier steps' fields and called workflows' outputs, filtered by type. The stored form stays a path or template string that the UI builds; typing `{{...}}` in prompt text stays possible, with an Insert value button. Validation warns about a reference to a field that no longer exists (9.1, 8). |
| D14 | **Recursion stays refused.** The motivating case is built without it: the split step decomposes an issue fully into ordered leaf issues in one step, and an orchestrator for-eaches over them with concurrency 1 (6.6). Recursion could be allowed later by lifting the save check (6.5), since the depth cap already exists. |

## 3. What exists, measured

| what | where | what it means here |
|---|---|---|
| One link per output | `workflow_step_links_answer` and `workflow_step_links_any` unique indexes (migration 000082); `CreateLink` replaces an output's link | a parallel split needs these indexes changed |
| A step is a prompt | `workflow_steps` has `name`, `prompt`, `skill_name`, `profile_name`, resources, `position`, `canvas_x/y`; no kind | a kind column is new |
| One cursor per run | `WorkflowEngine.walk` keeps `cur` (one step) and `inFlight` (one execution); `execute` runs in one goroutine per run (`Start`) | the walk becomes a frontier of branches; the one goroutine per run stays |
| Recovery from rows | `walk` rebuilds where it was from the last `workflow_run_steps` row; `StartStep` is idempotent on the session id | the same idea extends to one "last row" per branch |
| Loop cap | `maxStepExecutions` = 3, counted over every execution of the step in the run | needs a rule with branches (section 5.5) |
| Cancel | `cancelled` stops the **last** execution's session only, then `CancelOpenWorkflowRunSteps` | must stop every open execution and every child run |
| Stored output | `runStep` stores the whole reply object `{answer, output}` in `workflow_run_steps.output`, capped at 64 KiB by a CHECK | a path `steps.<step>.output.<field>` reads it as it is stored |
| Snapshot | `WorkflowRunSnapshot` (`server/workflow_runs.go`): inputs, steps, links; read in one repeatable-read transaction at start | gains the new step fields and the called workflows (D6); groups stay out (D1) |
| Graph advice | `validateGraph` (`server/workflow_graph.go`) keeps one target per `(from, answer)` in a map | must take several targets per output |
| Inputs | `{{name}}` of a declared input, `[a-z][a-z0-9_]*`, values are strings (`substitute`) | the mapping syntax extends this |
| Postgres | `postgres:18.6-alpine` in CI and deploy | `ON DELETE SET NULL (column)` (PG 15+) is available |
| Canvas | `WorkflowCanvas.svelte` (1437 lines), `workflowCanvas.ts`; SVG and Pointer Events, no library | replaced in IMM-3168 |
| YAML | IMM-3080 (in progress) proposes `version: 1`, steps and answers keyed by a stable `key`, `next` on an answer | gains kinds, parallel `next`, groups, step and workflow outputs (section 10) |
| Free output | `stepSchema` asks for `{answer, output}` with `output` any object; nothing checks its shape | declared fields (D11) give it a schema and a check |

## 4. Data model (a)

### 4.1 Step kinds

`workflow_steps.kind text NOT NULL DEFAULT 'prompt'`, CHECK in `prompt`, `join`, `sub_workflow`, `for_each`. Every existing step is a `prompt` step and behaves exactly as today.

| kind | runs a session | answers | fields of its own |
|---|---|---|---|
| `prompt` | yes, one per execution | declared, plus Any | today's: prompt, skill, profile, resources; `output_fields` (4.5) |
| `join` | no | none (Any only) | none |
| `sub_workflow` | no (the child run's steps do) | declared, plus Any: matched by label against the callee's final answer | `call_workflow_id`, `input_map` |
| `for_each` | no | none (Any only) | `call_workflow_id`, `input_map`, `list_path`, `concurrency` |

New columns: `call_workflow_id uuid NULL REFERENCES workflows(id) ON DELETE SET NULL`, `input_map jsonb NOT NULL DEFAULT '{}'` (object, at most 20 entries, each key `[a-z][a-z0-9_]*`, each value a template of at most 2000 characters), `list_path text NOT NULL DEFAULT ''` (at most 500 characters), `concurrency smallint NOT NULL DEFAULT 1` (CHECK 1 to 4; D10). A CHECK ties fields to kinds: only `prompt` may have a prompt, skill, profile, resources or `output_fields`; only `sub_workflow` and `for_each` may have `call_workflow_id` or a non-empty `input_map`; only `for_each` may have a `list_path` or a `concurrency` other than 1. The handler refuses answers on `join` and `for_each` (422).

**The kind is fixed at create.** A PATCH that sends a different kind is 422. Changing a kind in place would have to drop answers, links and fields of the old kind; deleting and re-adding the step is explicit about that.

**A deleted callee sets `call_workflow_id` to null**, it does not block the delete (the other option, `RESTRICT`, would make deleting any called workflow a 409 hunt). A null callee is a blocking warning (section 8), so a run cannot start with one. A run already started is not affected: it runs the callee from its snapshot (D6, 5.4).

### 4.2 Parallel split: several links on one output

Options: (1) allow one output to link to several steps; (2) add a `split` step kind whose outputs all run. **Pick (1).** The canvas already draws links from outputs, a second drag from the same output is the natural gesture, and a split step would be a node that does nothing but hold links. It also lets a decision step branch and fork in one place ("Looks fine" runs Build and Docs in parallel).

Schema (IMM-3164): drop `workflow_step_links_answer` and `workflow_step_links_any`; add unique indexes on `(from_step_id, answer_id, to_step_id)` where `answer_id IS NOT NULL` and on `(from_step_id, to_step_id)` where `answer_id IS NULL`, with `NULLS NOT DISTINCT` so an output holds at most one End link. Rules the handler enforces (422):

- at most **10 links per output**;
- an **End link may not share an output** with step links (an output either ends or goes somewhere);
- an answer's own links override Any's entirely: an answer with any link of its own follows only those; one with none follows **all** of Any's links.

API: `POST links` keeps today's meaning (it **replaces** every link of that output) unless the body has `"add": true`, which adds one more target (409 if that target is already linked from the output). So the list editor's single picker and the canvas reroute keep working, and a new gesture adds a branch. `DELETE links/{id}` removes one link.

Order of branches: the links of one output are ordered by the target's `position`, then by link id. The snapshot stores links in that order, so the engine numbers branches the same way after a restart.

### 4.3 The join's incoming-branch rule

A join belongs to **the innermost split that the arriving branch came from**. It releases when every branch of that split has settled: reached this join, ended (End or an unlinked output), or failed. A branch that ends before reaching the join simply does not contribute (that is how "only the blocking path needs a fix" works). Precisely:

1. A branch whose next step is a join stops there and waits.
2. When every branch of its split has settled and at least one waits at the join, the join executes once, in the **parent** branch (the branch that split), and that branch carries on from the join's Any link.
3. If waiting branches of one split sit at **two different joins**, the run fails ("branches of one split meet at different joins"). Validation warns about this shape in advance where it can.
4. A branch that is not inside any split (the run's root branch) passes through a join at once.
5. Failure is D3 (section 7).

Options considered: a static rule ("wait for every incoming link") deadlocks whenever a branch takes a conditional path that skips the join, which is the review loop's normal shape. The split-scoped rule needs no extra column on the join.

### 4.4 Groups (D1)

Table `workflow_step_groups`: `id`, `workflow_id` (cascade), `label` (trimmed, 1 to 100 characters, NUL refused), `created_by`, `updated_by`, `created_at`, `updated_at`, `UNIQUE (id, workflow_id)`. Membership is `workflow_steps.group_id uuid NULL` with a composite foreign key `(group_id, workflow_id)` to the group, `ON DELETE SET NULL (group_id)`, so a step cannot join another workflow's group and deleting a group keeps its steps. A step is in at most one group; groups do not nest.

No geometry is stored: the box is the bounding box of its members plus padding, so it can never disagree with the cards. Collapsed or expanded is a view preference kept in the browser (`localStorage`, as the Start node's place is), not a shared edit. Groups are not in the run snapshot and the engine never reads them. Routes (IMM-3170): `GET/POST .../groups`, `PATCH/DELETE .../groups/{groupID}` with the `WorkflowSteps` verbs, and `group_id` on the step PATCH (null clears).

### 4.5 Declared step outputs (D11)

`workflow_steps.output_fields jsonb NOT NULL DEFAULT '[]'`, prompt steps only: an ordered list of fields, each `{name, label, type, description, fields?}`.

| type | JSON | notes |
|---|---|---|
| `text` | string | |
| `number` | number | |
| `yes_no` | boolean | |
| `text_list` | array of strings | |
| `object_list` | array of objects | `fields` declares the object's fields, each of type `text`, `number`, `yes_no` or `text_list`: one level, no list of objects inside a list of objects |

- `name`: `[a-z][a-z0-9_]*`, at most 40 characters, unique in the step (or in the object). `label` 1 to 100 characters, `description` at most 500. At most 20 fields per step and 20 per object. NUL refused. The handler validates the shape (422); a CHECK keeps it an array.
- Every declared field is **required**; an empty string or an empty list is a valid value, so a step whose "Ready" answer has no children returns `[]`.
- The engine builds the reply schema from them: `output` becomes an object with one property per field (`description` from the field), all required. It **validates** the reply in Go before storing it: a missing field or a wrong type fails the step with the path named ("output field `leaves` item 3: `id` must be text"). Properties the step did not declare are dropped before the output is stored, not a failure.
- A step with no declared fields keeps today's free `output` object, unchecked.
- The stored output keeps its shape `{answer, output}`, so `steps.<step>.output.<field>` reads a declared field exactly as it reads a free one.

### 4.6 Workflow outputs (D12)

`workflows.outputs jsonb NOT NULL DEFAULT '[]'`: an ordered list of `{name, label, description, from}`, at most 20, names as for inputs. `from` is a path to one field of one step of the same workflow: `steps.<step>.output.<field>`, where the field is a declared field of a prompt step, or a field a sub-workflow or for-each step exposes (6.4). The output's type is the field's type, derived, never stored, so it cannot disagree with the step.

When a run ends `finished`, the engine computes its outputs: each from the latest finished execution of its step in the run, absent (JSON null) if that step never ran. They are stored in `workflow_runs.output` as `{answer, output: {<name>: <value>}}`, `answer` being the last finished execution's answer label. A workflow that declares no outputs keeps the fallback: the last finished execution's stored output (6.4). Declared outputs are what a caller sees, so a callee can be rearranged without breaking its callers as long as its outputs keep their names and types.

## 5. Run state (b)

### 5.1 One goroutine per run, a frontier instead of a cursor

The engine keeps **one goroutine per run** that owns every decision and every write of that run's executions. Its `cur` becomes a **frontier**: the set of open branches, each at a step. For each in-flight prompt step it starts a small helper goroutine that does `StartStep` then `AwaitStep` and sends the result back on a channel; the run goroutine picks the next steps, allocates `seq`, and writes rows. So `seq` stays unique without locks, and recovery stays "read the rows, rebuild the frontier".

### 5.2 Branch identity

`workflow_run_steps.branch text NOT NULL DEFAULT ''`. The root branch is `''`. When an execution with `seq` S finishes and its output follows N ≥ 2 links, it opens branches `S.0` to `S.(N-1)` (in the link order of 4.2), each a child of the branch S ran in, written as a `/`-separated path: a split at seq 9 inside branch `4.1` opens `4.1/9.0`, `4.1/9.1`. A join's execution row is in the parent branch. One link keeps the same branch; none ends it. `workflow_run_steps.step_kind text NOT NULL DEFAULT 'prompt'` is copied from the snapshot so the run view needs no snapshot lookup. A join, sub-workflow or for-each execution has a null `session_id`.

### 5.3 Child runs

A sub-workflow or for-each execution creates **child runs**: ordinary `workflow_runs` rows, in the same project, `started_by` the root run's starter, each walked by its own goroutine. A child's `snapshot` is copied from the top run's snapshot (5.4), never read from the live workflow tables. New columns on `workflow_runs` (IMM-3166):

- `parent_run_id uuid NULL` (FK to `workflow_runs`, cascade), `parent_step_execution_id uuid NULL` (FK to `workflow_run_steps`, cascade), `root_run_id uuid NULL` (the top run; null on a top run), `depth integer NOT NULL DEFAULT 0` (CHECK 0 to 3), `item_index integer NULL` (0 for a sub-workflow, the item's index for a for-each);
- a CHECK that the four parent columns are all null (top run, depth 0) or all set (depth ≥ 1);
- `UNIQUE (parent_step_execution_id, item_index)`: creating a child is `INSERT ... ON CONFLICT DO NOTHING` then a read, so a restart never makes a second child for the same item;
- `output jsonb NULL` (64 KiB CHECK as on executions): the child's final output, written with its final status (section 6.4).

The parent's goroutine waits for its children through an in-process signal the engine sends when any run ends, with a poll every 15 seconds as a backstop (another server may have ended it). The runs list shows top runs only by default (`parent_run_id IS NULL`); `get-workflow-run` returns a `children` summary (id, `parent_step_execution_id`, `item_index`, status) so the run view can draw them.

### 5.4 Where the callee's snapshot comes from (D6)

Owner decision D6: **every called workflow is snapshotted when the run starts.** The start route, in the same repeatable-read transaction that reads the workflow, follows every `call_workflow_id` of every sub-workflow and for-each step, recursively, and adds each callee once to the snapshot:

- `WorkflowRunSnapshot` gains `called: {<workflow id>: <WorkflowRunSnapshot without its own called>}`, keyed by workflow id, each callee once however many steps or levels call it. Each step's `call_workflow_id` resolves through this map.
- The walk stops at the depth cap (3): a callee that would sit at depth 4 is a 422 at start ("workflows nest deeper than 3"), and so is a cycle that a race between two saves let through (6.5). A null callee is `missing_workflow`, also a 422 (section 8).
- A child run's `snapshot` is its callee's entry, copied from the **top** run's snapshot with the same `called` map, so a grandchild resolves from the same frozen set. Nothing in the run tree reads the live workflow tables after the start.
- So an edit to a callee during a run never reaches it, a callee deleted after the start still runs from the snapshot, and every item of a fan-out runs the same definition.
- The cost is size: each callee is a few KB of jsonb, once per callee, stored once per child run as well. The 100-child cap bounds it.

### 5.5 Recovery on restart

`Begin` already lists every open run; child runs are open runs, so each resumes in its own goroutine. A parent rebuilds its frontier from its rows alone:

- for each branch, its last execution decides: pending or running is in flight (a prompt step is awaited as today; a sub-workflow or for-each is awaited through its child runs, creating any item that has no row yet from the top run's snapshot); finished with one next step is a branch at that step (waiting, if it is a join); with two or more it is split (its child branches are rebuilt the same way, starting at their link targets if they have no row yet); with none it has ended; failed is failed;
- a split is closed once its parent branch has an execution after the splitting one (the join's).

An insert that loses on `(run_id, seq)` means another engine is walking the run (a rolling update): the goroutine re-reads the rows and rebuilds. A lease stays the follow-up `docs/workflows.md` already names.

### 5.6 The 3-execution loop cap with branches

An execution can **see** the executions of its own branch and its ancestors, and those of branches already joined into them; not those of a sibling still running. The cap counts the step's **visible** executions: a step about to run with 3 visible executions fails its branch. The same visibility decides which earlier outputs a prompt step gets as context and which execution a `steps.<step>` path reads. Each child run has its own cap. A side effect, accepted: a step on both sides of a split (a diamond) counts twice after the join.

## 6. Mapping, fan-out and recursion (c)

### 6.1 Templates

`input_map` maps each callee input name to a template. A template is text with `{{ ... }}` expressions:

| expression | value |
|---|---|
| `{{name}}` | the calling run's input `name` (today's rule) |
| `{{steps.<step>.<path>}}` | a path into the latest visible finished execution of `<step>`'s stored output, which is `{answer, output}`: so `{{steps.split.output.children}}` and `{{steps.split.answer}}` |
| `{{item}}`, `{{item.<path>}}`, `{{item_index}}` | in a for-each only: the current item, a path into it, its index from 0 |

- `<step>` is the step's name as a slug: lowercase, every run of characters other than `a-z0-9` becomes `_`, trimmed of `_` ("Assess size" is `assess_size`). Names are unique ignoring case but slugs need not be; an ambiguous slug is a warning at save and fails the step at run.
- `<path>` is `.`-separated segments, each a key (`[A-Za-z_][A-Za-z0-9_-]*`) or an array index (digits). With declared fields (4.5, 4.6) the path has a type, which the pickers (9.1) and validation (8) use; a path into a free output has no type and is not checked.
- People do not type these (D13): the pickers build them. A rename of a step rewrites `steps.<old slug>` in its workflow's prompts, input maps, list paths and outputs in the same transaction, so a rename never breaks a reference.
- A string value is inserted as it is; a number, boolean, object or array as compact JSON; a missing path or null as `""`. A value is not expanded again.
- Inside a for-each, `item` shadows a calling input named `item`.
- The resolved values go through the start route's rules for the child: an undeclared input or a blank required one fails the step, as does a value over 10000 characters.

The same expressions work in a prompt step's prompt (D13: placeholders are picked, not typed), resolved at the step by the same resolver and visibility (5.6); `{{item...}}` is not available there. An expression in a prompt that resolves to nothing is `""`, as an absent optional input is today. Earlier outputs still go into the prompt as context.

### 6.2 The for-each list

`list_path` is a bare path, no braces: `steps.split.output.leaves`. With declared fields it must name a `text_list` or `object_list` field, or a list a sub-workflow or for-each step exposes (warned at save, 8). At run it must resolve to a JSON array, else the step fails ("`steps.split.output.leaves` is not a list"). An empty list finishes the step at once with no child runs. The item variable is always `item`: a `text` item is `{{item}}`; an object item's fields are `{{item.<field>}}`. A for-each calls a workflow, so items never nest within one workflow's scope.

### 6.3 Caps

| cap | value | when exceeded |
|---|---|---|
| items in one for-each | 50 | the step fails before any child starts |
| child runs of one for-each running at once | the step's `concurrency`, 1 to 4, default 1 (D10) | the rest wait; children are created in item order as slots free, so 1 is a strict burn-down in list order |
| child runs in one run tree (all depths) | 100 | the step that would create the 101st fails |
| prompt sessions running at once in one run tree | 8 | further steps wait for a slot (an in-memory semaphore keyed by `root_run_id`; one replica, as today) |
| depth | 3 | the start route refuses (422) a call chain deeper than 3 while it snapshots (5.4); the engine keeps the check as a guard |
| links on one output | 10 | 422 at write |

Only prompt steps hold a session slot; a waiting sub-workflow, for-each or join holds none, so the caps cannot deadlock. All but `concurrency` are constants in the engine, not settings. The worked example (6.6) fits them: up to 50 leaves, one child run each, well under 100.

### 6.4 The step's result

- **Sub-workflow** (D4): the child's final output is its `workflow_runs.output` (4.6): its declared outputs when the callee declares any, else the stored output of its last finished execution by `seq`. The step's stored output is `{answer, output, run_id}`: the child's last answer label, that `output` object, and the child's id. So the step exposes the callee's declared outputs, typed, as `steps.<step>.output.<name>`. The label is matched against the step's declared answers as `chooseAnswer` does; no match is Any. A child that fails or is cancelled fails the step.
- **For-each** (D12): `{answer: "Any", output: {items: [...], count, finished, failed, skipped}}`. `items` is in item order, each `{index, run_id, status, answer, output}` where `output` is the child's outputs; the counts are numbers. Typed: `items` is a list of objects whose fields are `index` (number), `status` and `answer` (text) and `output` (the callee's declared outputs). That nests one level deeper than an author may declare (4.5); the pickers show it as a path and the rule stays for declarations only.
- **Join**: `{answer: "Any", output: {branches: [{branch, step, status, answer, output}]}}` in branch order.
- Over 64 KiB, the per-item and per-branch `output` fields are dropped and `"truncated": true` is set, rather than failing a run whose work all succeeded.

### 6.5 Recursion (refused, D14)

- **At save**: setting a callee (create or PATCH of a sub-workflow or for-each step) walks the organization's call graph (every step with a `call_workflow_id`) and is 422 if the callee can reach the workflow being edited, itself included.
- **At start**: the recursive snapshot (5.4) refuses a cycle or a chain deeper than 3 (422), which catches what a race between two saves let through.
- **Later**: recursion can be allowed by lifting the save check alone. The depth cap, the tree-wide caps and the run-start snapshot already exist; the snapshot would then need to visit each workflow once by id so a cycle terminates.

### 6.6 Worked example: decompose, then burn down (D14)

The motivating case without recursion. Workflow **Implement** (A) takes one issue id: plan, implement, push a PR, review, fix, as issue-flow does today. Workflow **Deliver an epic** is the orchestrator:

1. **Split** (prompt). Input `{{epic}}`. It decomposes the epic fully, as deep as needed, into discrete leaf issues, files them, and answers `Split` with declared output `leaves` (`object_list` of `{id: text, title: text}`), ordered so each leaf comes after the ones it depends on. It answers `Ready` with `leaves` empty when the epic is small enough to implement as it is.
2. `Split` links to **Burn down** (for-each): callee Implement, list `steps.split.output.leaves`, input map `issue: {{item.id}}`, concurrency 1. Each leaf runs Implement in order; after a failure no further leaf starts (D7) and the step fails with every result recorded.
3. `Ready` links to **Implement the epic** (sub-workflow): callee Implement, input map `issue: {{epic}}`.
4. Both end the run. Implement declares an output `pr_url` (text) from its push step, so Burn down exposes `items[].output.pr_url` and `count`, `finished`, `failed` and `skipped` to anything after it, such as a summary step.

Every reference above is chosen in pickers (9.1): `leaves` is offered for the list because it is a list, `item.id` for the mapping because it is a field of the item.

## 7. Permissions and failure (d, e)

**Permissions.**

- The callee must be in the same organization as the calling workflow: checked at save (the query names the organization, 422 otherwise) and again when the start route snapshots each callee (the query joins the workflow to the project's organization, as `start-workflow-run` does). Child runs use only the snapshot, so nothing later can swap in another organization's workflow.
- Every child run is `started_by` the root's starter. Before creating a child run and before every step of every run in the tree, the engine checks that the starter still holds `Workflows: Run`, `AgentMessages: Create` and `AgentConversations: Create` in the project (today's `missingPermission`). A failed check fails that step's branch.
- Setting a callee needs `WorkflowSteps: Create` or `Patch`, as any step field; no new permission.
- A child run is read with `WorkflowRuns: Read` in the project like any run. **Cancel on a child run is 409** ("cancel the run that started it"): a child cancelled alone would look like a failure to its parent.

**Failure (D3).**

- A failed step fails its **branch**; sibling branches carry on, including starting their next steps, until they settle. When the split settles, its join (or, with no join, the split itself) fails the parent branch with every branch's result recorded in the join's row. The failure climbs split by split; the run fails when the root branch fails. With no split this is today's behaviour: a failed step fails the run.
- A for-each waits for every running child. After a child fails it **starts no further items** (D7); those are recorded as `skipped` in its output. Then the step fails. With concurrency 1 that is the failed item and nothing after it.
- A sub-workflow step fails when its child fails.
- The run's `error` names each failed branch or item and its reason.
- **Cancel cascades.** Cancelling a top run marks it, every open run with that `root_run_id`, and their open executions `cancelled`, and stops the session of **every** open execution in the tree (not only the last one, as `cancelled` does today), and ends their goroutines.

## 8. Graph validation (f)

Advice computed on read by `validateGraph`, as today. It must accept several targets per output (today's `linked` map keeps one). **Blocking** means `start-workflow-run` refuses (422) when it is present, as `no_exit` and `no_steps` do now.

| kind | blocking | meaning |
|---|---|---|
| `missing_workflow` | yes | a sub-workflow or for-each step has no callee (never set, or deleted) |
| `no_list_path` | yes | a for-each step has no list path |
| `join_single_branch` | no | a split upstream of the join has only one branch that can reach it, so it waits for nothing |
| `join_without_split` | no | no split is upstream of the join; it passes through |
| `joins_disagree` | no | branches of one split can reach two different joins (fails at run if they do) |
| `unknown_step_ref` | no | an `input_map` template or `list_path` names a step slug that is not in the workflow |
| `ambiguous_step_ref` | no | two steps share the slug a template uses |
| `unknown_field` | no | a template, list path or workflow output names a field the step (or the callee's outputs) no longer declares; a step with free output is not checked |
| `not_a_list` | no | a for-each list path names a declared field that is not a list |
| `missing_output_source` | no | a workflow output's `from` names a step or field that no longer exists (the output is null at run) |
| `missing_input` | yes | a required input of the callee has no mapping |
| `undeclared_input` | yes | the map names an input the callee does not declare |

The last two are blocking because the start route snapshots the callees (D6) and checks the maps against the very definitions the run will use. A mapped value that resolves blank at run time still fails the step (6.1). `no_exit` and `unreachable` keep their meaning, with every link of a split followed. A reference is only offered by the pickers when it is valid, so these warnings mostly appear after a field, output or step is removed elsewhere.

## 9. The graph library (g)

**Svelte Flow (`@xyflow/svelte`) is confirmed.** Measured 2026-12-09:

- **Version and fit**: 2.0.3, peer `svelte ^5.25.0`; `ui/package.json` pins `svelte` 5.57.3, so it fits. Dependencies: `@xyflow/system` 1.0.1 (the shared React Flow core, d3-zoom, d3-drag, d3-selection, d3-interpolate) and `@svelte-put/shortcut`. Last published 2026-11-23.
- **Licence**: MIT (both packages), compatible with the project's AGPL-3.0-only.
- **Bundle size**: a minimal Vite 7.3.7 build with `svelte` 5.57.3 that mounts `SvelteFlow` and `Controls` is 224 KB minified, 75 KB gzipped, against 27 KB, 11 KB gzipped, for the same app without it: about **64 KB gzipped of JavaScript plus 3 KB of CSS**. It should load as a chunk of the workflow page only (IMM-3168 to check with the real build).
- **Accessibility**: nodes and edges are focusable (`nodesFocusable`, `edgesFocusable`), selected nodes move with the arrow keys, an `aria-live` region announces moves, labels are set with `ariaLabelConfig`, and `ariaRole` is settable per node. There is no keyboard way to draw a link.
- **Touch**: pan and pinch zoom through d3-zoom (`zoomOnPinch`), `connectionRadius` for a generous drop target, and click-to-connect (`clickConnect`: tap a handle, then tap the target) where dragging is awkward. 44px handle hit areas need our own handle styling (**unverified** on a phone until IMM-3168).
- **Fit for the new kinds**: custom node types (join, sub-workflow, for-each, Start), several edges per handle (parallel links), and a background node for a group box.

**What the list editor keeps** (`WorkflowSteps.svelte`): it stays the keyboard and screen-reader path for everything, including the new kinds: a kind choice when adding a step, the callee picker, one picker per mapped input, the list picker, the concurrency, the output fields editor, a group picker, and **Add another next step** under each output for parallel links. The output dialog's Next step picker on the canvas stays too, since the library cannot link by keyboard. The canvas's own link routing (`route()` in `workflowCanvas.ts`) may survive as a custom edge if the library's step edges route worse; IMM-3168 decides at parity.

### 9.1 Pickers instead of typed paths (D13)

The UI never asks for a path or for JSON. Every reference is a picker (a native `select` or a listbox with grouped options, so it works by keyboard and at 390px) over what is valid at that point, and the UI writes the stored string:

- **Sources**: the workflow's inputs; the declared fields of every step upstream of this one in the graph (ancestors through links), and the fields that upstream sub-workflow, for-each and join steps expose (6.4); in a for-each's input map, the item (a `text` item) or the item's fields (an object item). Each option shows the step name and field label, not the path.
- **Filtered by type**: the for-each list picker offers only lists (`text_list`, `object_list`, a for-each's `items`); an input mapping offers every scalar and also lets the author add fixed text around the value (the template's text parts), since callee inputs are strings.
- **Prompts**: the prompt editor keeps free text, and an **Insert value** button opens the same picker and inserts the `{{...}}` at the cursor. Typing one by hand still works.
- **Free outputs**: a step with no declared fields offers only `answer` and the whole `output`; to pick inside it, declare the fields.
- **Workflow outputs** (4.6) are chosen the same way: a step, then one of its fields.
- **Field editor**: a step's output fields are edited as rows (name, label, type from a select, description; an object list opens a nested row list for its fields), never as JSON Schema.
- **Stale references** show the validation warning (8) on the step, with the picker showing the missing value as missing rather than dropping it.

## 10. YAML (h, for IMM-3080 and IMM-3171)

The format stays `version: 1`; every addition is optional, and a file without them means what it means today. The importer must decode **strictly** (an unknown field is a 400 with its path), so a server without these additions refuses a file that uses them rather than dropping them.

```yaml
version: 1
name: Issue flow with split
outputs:                           # workflow outputs (4.6)
  - name: results
    label: Results per child issue
    from: steps.fan_out.output.items
groups:
  - key: review
    label: Review loop
steps:
  - key: assess_size
    name: Assess size
    prompt: ...
    outputs:                       # declared output fields (4.5); absent means free output
      - name: children
        label: Child issues
        type: object_list
        fields:
          - {name: identifier, label: Identifier, type: text}
    answers:
      - key: split
        label: Split
        next: fan_out
      - key: fine
        label: Fine as is
        next: [build, docs]        # a list is a parallel split; a single key stays valid
  - key: fan_out
    name: Fan out
    kind: for_each                 # absent means prompt
    workflow: Issue flow           # the callee by name, resolved in the importing organization
    list: steps.assess_size.output.children
    concurrency: 1                 # 1 to 4, default 1
    inputs:
      issue: "{{item.identifier}}"
  - key: build
    name: Build
    group: review
    prompt: ...
  - key: wait
    name: Wait for both
    kind: join
```

- `kind`: `prompt` (default), `join`, `sub_workflow`, `for_each`.
- `workflow`: the callee's name. Import resolves it in the importing organization; no match is a 400 at that path. A call cycle is a 400, as section 6.5 refuses it.
- `inputs` on a sub-workflow or for-each step is its `input_map`; `list` is its `list_path`; `concurrency` is its concurrency.
- `outputs` on a step is its declared fields, with `fields` for an object list; `outputs` at the top is the workflow's outputs, each with `from`.
- `next` takes a key or a list of keys, wherever v1 puts a link (answers and Any).
- `groups` lists groups by key; a step's `group` names one.
- The exporter uses the step's name slug (6.1) as its `key` when the slugs are unique, so the keys match the `steps.<step>` paths in templates.

## 11. Questions the owner answered (2026-12-09)

All four were answered the day they were asked; none is open. Recorded as D6 to D9 in section 2. The owner added D10 to D14 the same day. On D14 the owner first allowed recursion (depth 5, a larger tree cap), then withdrew it in favour of decompose-then-burn-down (6.6); the ADR keeps the refusal and depth 3.

- **Q1. When are called workflows snapshotted?** Proposed: when the step runs. **Answered: when the run starts**, recursively, bounded by the depth cap (D6, 5.4).
- **Q2. After a for-each child fails, start further items?** Proposed: no. **Answered: no**; running ones finish, the rest are `skipped`, then the step fails (D7).
- **Q3. The caps** (6.3). **Accepted as proposed** (D8).
- **Q4. May a sub-workflow step branch on the callee's final answer?** Proposed: yes. **Accepted** (D9).

## 12. What each issue must build

Migrations take `main`'s highest number plus one when they land (goose refuses out of order). Order: IMM-3164, then IMM-3165, IMM-3166, IMM-3167 one after another (all three change `walk`); IMM-3176 (step outputs) after IMM-3164 and before or beside IMM-3165; IMM-3177 (workflow outputs) after IMM-3166; IMM-3178 (mapping pickers) after IMM-3176 and IMM-3177; IMM-3168 runs in parallel from now; IMM-3169, IMM-3170 and IMM-3171 after IMM-3164.

**Typed validation does not wait.** IMM-3164 lands first and checks only that a list path or template is well formed and names a step that exists (`unknown_step_ref`); it accepts any field path, since nothing declares fields yet. IMM-3176 adds the typed checks (`unknown_field`, `not_a_list`) for steps that declare fields; paths into a free output stay unchecked for good.

**IMM-3164: schema, API and graph validation**
- Migration: `workflow_steps.kind`, `call_workflow_id`, `input_map`, `list_path`, `concurrency` and their CHECKs (4.1); the link unique indexes replaced (4.2).
- Step routes: `kind` on create (immutable after), the new fields with the PATCH conventions of `profile`; answers refused on `join` and `for_each`; same-organization callee check and the recursion check (6.5).
- Link routes: `add: true`, at most 10 links per output, no End beside step links (4.2).
- Snapshot: `kind`, `call_workflow_id`, the callee's name, `input_map`, `list_path`, `concurrency` on `RunSnapshotStep`; links in the order of 4.2; groups excluded. The start route snapshots every called workflow recursively into `called`, keyed by workflow id, each once, in the same transaction, and refuses (422) a nesting deeper than 3, a cycle, and the blocking warnings of section 8 on any workflow in the set (5.4, D6).
- `validateGraph`: several targets per output and the warnings of section 8; `start-workflow-run` refuses the blocking ones.
- A template parser and path resolver (6.1) as a pure function with unit tests, used by validation here and by the engine issues; well-formedness and step existence only (see *Typed validation does not wait*).
- OpenAPI, generated client, `docs/workflows.md`.

**IMM-3165: parallel branches and join**
- Migration: `workflow_run_steps.branch` and `step_kind` (5.2).
- The frontier in one goroutine with helper goroutines per in-flight session (5.1); branch numbering (5.2); the join rule (4.3) and join output (6.4); visibility for prior context, the loop cap and paths (5.6); D3 for branches (7).
- Recovery from rows (5.5), including the lost `seq` insert.
- Cancel stops every open execution's session (7). The end notice goes to the last execution that has a session.

**IMM-3166: sub-workflow step**
- Migration: the `workflow_runs` columns of 5.3, including `output`.
- Child creation (idempotent), the child's snapshot copied from the top run's `called` map, with that map (5.4, D6; never from the live tables), input mapping through the shared resolver (6.1), the permission check at creation (7), the depth guard, the sub-workflow result and answer matching (6.4).
- Waiting through the in-process signal plus the 15 second poll (5.3); recovery of children (5.5); cancel cascade over `root_run_id` and 409 on cancelling a child (7); the runs list hides children by default and `get-workflow-run` returns `children`.
- The tree-wide session semaphore (6.3), since the first child runs make it reachable.

**IMM-3167: for-each**
- `list_path` resolution and the item variable (6.2), the item and tree caps (6.3), the step's `concurrency` (D10; 1 is strict list order), children created in item order as slots free, each with the callee's snapshot from the top run's `called` map (5.4, D6), the skip-after-failure rule (7, D7), the for-each result and truncation (6.4).

**IMM-3176: step outputs (D11)**
- Migration: `workflow_steps.output_fields` (4.5). Step routes take and return it (prompt steps only, 422 otherwise); the snapshot carries it.
- The engine builds the `output` schema from the fields, validates the reply in Go, fails the step naming the field, drops undeclared properties.
- Prompt placeholders: the resolver (6.1) in `buildStepPrompt`, with the visibility of 5.6.
- Typed validation: `unknown_field` and `not_a_list` (8) for steps that declare fields, and the type of a path for IMM-3178.
- The field editor rows in the step dialog and the list editor (9.1).

**IMM-3177: workflow outputs (D12)**
- Migration: `workflows.outputs` (4.6). Workflow routes take and return it; the snapshot carries it.
- The engine computes outputs when a run finishes into `workflow_runs.output`; sub-workflow and for-each results expose them with the for-each counts (6.4); the types of exposed fields for validation and pickers; `missing_output_source` and `unknown_field` on callers (8).
- The outputs editor on the workflow page (a step picker, then a field picker).

**IMM-3178: mapping pickers (D13)**
- The pickers of 9.1 for input maps, the for-each list, the item mapping and workflow outputs, in the canvas dialogs and the list editor; Insert value in the prompt editor.
- A read route or an extension of the step list that gives, per step, the typed references valid there (inputs, upstream fields, exposed fields), so the UI does not re-derive the graph rules.
- Rename rewriting: a step rename rewrites `steps.<old slug>` references in the same workflow in the same transaction (6.1).

**IMM-3168** ports the canvas to Svelte Flow at parity (section 9). **IMM-3169** draws the new node kinds, parallel links, branches and child runs from the fields above. **IMM-3170** builds groups (4.4). **IMM-3171** extends the YAML (section 10), including step `outputs`, workflow `outputs` and `concurrency`.
