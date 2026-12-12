# ADR 0006: For-each with an inline body

Status: Accepted 2026-12-11 (IMM-3216, epic IMM-3215). The owner settled the design's open questions the same day (section 2). Extends ADR 0005, which stays the authority for everything this record does not change. Not yet built: the issues under IMM-3215 build it.

The design was read on `main` at `2c4d2c5`; where its working notes differ from this record, this record wins.

## 1. Context

Since IMM-3167 a for-each step runs **one called workflow** per item (ADR 0005 D2, `docs/workflows.md`, *For-each steps*). To run two steps per item a person must make a separate workflow and map `{{item}}` into it. The new editor (IMM-3191) draws a for-each as a container, so people expect to drop steps into it.

This ADR lets a for-each hold an **inline body**: ordinary steps and links, run once per item. It also makes the existing `sub_workflow` kind a Workflow step usable anywhere, including in a body.

## 2. Owner decisions (2026-12-11)

- **Yield outputs replace declared body outputs.** Any body step may be marked `yield`. Each finished execution of a yielding step appends one entry to the for-each's `yields` (section 3.5).
- **Depth.** A body is a child run per item, so it counts as one of the 5 call-depth levels, as the call form does.
- **Classic editors are retired**, not taught about bodies. The new editor must first cover what only the classic editors do today (for example input mapping for workflow calls); that is a separate issue.
- **Not now:** no access to the outer item from a nested for-each, and no branching on item answers (the for-each keeps only Any and the D7 failure rule).

## 3. Decision

### 3.1 Data model

A body step is an ordinary `workflow_steps` row with a new nullable `parent_step_id` naming its for-each: foreign key `(parent_step_id, workflow_id)` to `workflow_steps(id, workflow_id)` with `ON DELETE CASCADE`, plus an index. Null is top level. Under the workflow lock the handler checks what a CHECK cannot: the parent is a `for_each` of the same workflow with no `call_workflow_id`, no step is its own ancestor, and a for-each with body steps cannot get a `call_workflow_id` (422).

Positions stay global and dense. A **scope** (top level, or one body) starts at its lowest-positioned step, so the top-level start becomes "the lowest top-level step" rather than position 0. The editor writes rows depth first, so a body sits right after its for-each.

Groups, Repeat and nested for-each need nothing new inside a body: each is already plain steps and links in one scope, and every row carries the body's `parent_step_id`. A group's members must share a scope (422).

### 3.2 Scoped links

A link must have both ends in one scope: 422 on write, and a blocking warning for inconsistent rows. Moving a step to another scope (a `parent_step_id` PATCH) drops its crossing links in the same transaction. Inside a body an End link or an unlinked output **ends the item**; the for-each's own Any link, in its parent scope, continues after the loop. The 10-link cap and End rules are unchanged within a scope.

### 3.3 A body runs as a child run per item

When a for-each with a body starts, it resolves `list_path`, freezes the outer scope (3.4), and creates one **child run** per item. The child's snapshot is the body plus the parent's declared inputs, its `inputs` copy the parent's values, and a new `workflow_runs.item jsonb` holds the item. `workflow_id` is the same workflow; `workflow_name` is `<workflow> › <for-each name>`.

This reuses everything the call form already has: `childRunAt` and its `(execution, item_index)` idempotency, concurrency 1 to 4, D7 skipping, cancel cascade, restart recovery, the item and tree caps, and the run view's children and breadcrumbs (IMM-3181). Per-run limits apply per item: `maxRunBranches` (100) per item run, and `maxStepExecutions` (3) per item, so a Repeat gets 3 rounds per item.

The run snapshot's `RunSnapshotStep` gains `body: {steps, links}` on a for-each with a body. The top `steps` and `links` hold top-level rows only, so older runs read as before. The start route walks body steps for `call_workflow_id`s so a Workflow step in a body has its callee snapshotted (D6).

### 3.4 Template scope

- In a body, `{{item}}`, `{{item.<path>}}` and `{{item_index}}` work in every template, prompts included, from `run.item`.
- `steps.<slug>` looks first at the body run's own executions, then at the **frozen outer scope**: the outputs of the outer steps the body's templates reference (`templateRefs`), as visible to the for-each when it started, stored in `workflow_run_steps.scope jsonb` (256 KiB CHECK; over it the step fails before any child starts). A nested body inherits that scope with its parent's visible outputs merged in. An inner `{{item}}` hides the outer one.
- Outside a body, body steps are invisible; read the for-each's `yields`.
- A body prompt's context is the body run's own earlier executions; outer steps arrive only through placeholders.
- In a body, `list_path` may be `item.<path>`, so a nested for-each can loop over a field of the item.

### 3.5 Yield

Any body step (a prompt step, a Workflow step, a nested for-each, a parallel group's join) may be marked **yield** (a step flag; YAML `yield: true`). Each finished execution of a yielding step appends one entry:

```json
{"item_index": 0, "step": "plan", "answer": "Any", "output": {}}
```

- `step` is the slug of the step that yielded, so later steps can tell entries apart. Entries need not share a shape, a body may have several yielding steps, and a yielding step inside a Repeat yields once per round.
- Order: by item index, then by execution `seq` within the item.
- A failed or skipped item keeps the entries it yielded before it stopped.
- A body with no yielding step yields nothing. That is allowed, not a warning.

For a body, the for-each's stored result is `{answer: "Any", output: {yields, count, finished, failed, skipped}}`. The item's last-step `answer` and `output` are not exposed as `items`; yields replace them.

### 3.6 Back-compat with the call form

The call form (a for-each with `call_workflow_id` and `input_map`) stays, unchanged in the engine, with its `items` output. It is a compact encoding of "one Workflow step per item", one depth level cheaper than a body holding a Workflow step. No data migration.

The new editor loads a call-form for-each as a body showing one Workflow step, drawn as yielding, and saves it back in call form while that is all the body holds. Adding a second step converts it: PATCH the for-each to clear `call_workflow_id` and `input_map`, create a `sub_workflow` body step carrying them (marked yield), then the new step and links. `{{item}}` in the moved map stays valid.

### 3.7 YAML

A for-each has either `workflow` and `inputs` (as today) or `steps`, a nested list in the same format. Keys are unique across the file; `next` names keys of the same list only. Still `version: 1`; strict decoding makes an older server refuse a file with a body.

```yaml
steps:
  - key: split
    name: Split
    output_fields: [{name: issues, label: Issues, type: object_list, fields: [{name: id, label: Id, type: text}]}]
  - key: each_issue
    name: Each issue
    kind: for_each
    list: steps.split.output.issues
    concurrency: 2
    steps:                         # the body, run once per item
      - key: plan
        name: Plan
        prompt: "Plan {{item.id}}"
        next: implement
      - key: implement
        name: Implement
        kind: sub_workflow
        workflow: Implement
        inputs: {issue: "{{item.id}}", plan: "{{steps.plan.output.summary}}"}
        yield: true
    next: summarise
  - key: summarise
    name: Summarise
    prompt: "{{steps.each_issue.output.count}} issues done"
```

### 3.8 Validation

`validateGraph` stays a pure function over steps and links and runs **once per scope**, so `unreachable`, `no_exit` (the item can never end; blocking), the join warnings and `no_steps` keep their meaning in a body. New kinds:

| kind | blocking | meaning |
|---|---|---|
| `cross_scope_link` | yes | a link joins steps in different scopes |
| `empty_body` | yes | a for-each with neither body nor callee (replaces `missing_workflow` there) |
| `body_and_call` | yes | a for-each with both |
| `body_step_ref` | no | a template outside a body names a body step (resolves empty) |
| `item_outside_body` | no | `{{item...}}` in a top-level template |
| `deep_body` | no | bodies nest deeper than 4 (the depth cap); since IMM-3240 only a row saved before the API held the cap |
| `read_before_run` | no | a body template names a body step that hides a same-named outer step and has not run yet (resolves empty; added by IMM-3241) |

`not_a_list` and `unknown_field` also check an `item.<path>` list path against a declared `object_list`. The start route refuses the blocking warnings in every scope of every workflow in the called set.

### 3.9 Depth

Each body item is a child run, so a body costs one of the 5 depth levels and one of the 200 runs per tree per item, as the call form does. A body holding a Workflow step costs two levels.

**The cap (IMM-3240, owner decision 2026-12-12).** Bodies nest at most 4 deep, a top-level for-each's body being depth 1, and the API holds it as the editor and the YAML importer do: the step routes refuse (422, `checkStepScope`) a create or a move that would put a step, or the deepest step of its own body, deeper. So every saved workflow exports to a file that imports again. A row saved before the API held the cap keeps working as it did, can be changed by a write that does not make it deeper, and gets `deep_body` until it is made shallower. A workflow output reads only a top-level step: a body step runs in a child run per item and is refused as an output's source.

## 4. Consequences

- One engine path for bodies and calls; no new fan-out, skip or restart rules.
- The editor's run mode selects an item and shows its child run on the body cards.
- Nesting is cheap to author but spends depth; the API refuses more than 4 levels (IMM-3240), and `deep_body` warns about an older row past it.
- Body outputs are reachable only through `yields`, which are untyped.
- The API gains `parent_step_id` on steps and `item` on run `children` entries (cut to 500 characters); OpenAPI and client are regenerated.
- The classic editors are not extended. Until they are retired, a workflow with a body must not be editable there.

## 5. Alternatives rejected

**A hidden child workflow per for-each.** Save a body as a hidden workflow and keep the call form underneath. Rejected: it doubles every workflow-level concern (permissions, export, rename, delete, the called map) for something that is not a workflow to anyone, and a body could read outer steps only through mapped inputs.

**Branches in the same run.** Fan out body steps as branches of the parent run, one branch per item. It costs no depth level, but:

- it needs a new fan-out in the branch walker with its own skip and restart rules;
- each body step runs up to 50 times in one run, so the run graph shows `×N` and hides which item ran;
- 50 items with a parallel group exhaust `maxRunBranches` (100);
- `maxStepExecutions` (3) counts per branch, and `steps.<slug>` after the loop is ambiguous.

The child run per item reuses `childRunAt` and IMM-3181's run view as they are; the depth level is the accepted cost (section 2).

## 6. Open items

- **Classic editor retirement.** The new editor must first reach parity (input mapping for workflow calls, the keyboard and screen-reader path the list editor gives). A separate issue under IMM-3215.
- **Yield storage and size.** Settled in IMM-3222: `yield` is a boolean column `workflow_steps.yield`, default false (migration 000128), in the step create, PATCH and list routes, the run snapshot, YAML, OpenAPI and the client. `yields` follows the call form's per-item rule: over 64 KiB each entry's `output` is dropped (its `item_index`, `step` and `answer` kept) and `truncated` is set.
- **Yield outside a body.** Settled in IMM-3222: refused. `yield: true` on a top-level step is a 422 on create and PATCH ("only a step inside a for-each body can yield"), and so is a `parent_step_id` PATCH that moves a yielding step to the top level unless it also sends `yield: false`; a CHECK holds the rule in the table, and the YAML import reports it at the step's path. Any kind may yield in a body, a join and a nested for-each included.
- **Typed yields.** A way to give entries a typed `output` for pickers is a later decision, not part of this cut.
- **Outer item** in a nested for-each, and **branching on item answers**: not now (section 2); revisit when a workflow needs them.

## 7. Work

Epic IMM-3215 holds the issues: storage and scoped links, per-scope validation, the snapshot body, the engine and yields, template scope, YAML, and the new editor's model, load, save, Workflow card and run mode. IMM-3216 lands this record.
