# Questions and permissions

In a session that is not unattended, a turn can stop on a person:

- a `permission_requested` event: a tool call that needs approval;
- a `question_asked` event: the agent's `AskUserQuestion`.

The turn waits until someone answers. If nobody answers within the server's `HUDDLE_PERMISSION_TIMEOUT` (10 minutes by default), the permission is denied, the question is answered for nobody (the model is told nobody answered in time), and the turn carries on. In an unattended session either one fails the turn with `FailureUnattendedTool` and ends the session `failed` (see [Session modes](session-modes.md#unattended-sessions)).

## Seeing them

`Watch` delivers them to `Handlers.PermissionRequested` and `Handlers.QuestionAsked`, and the answer to `PermissionResolved` and `QuestionAnswered`:

- `PermissionRequested` has the `RequestID` to answer, the `ToolCallID` and `ToolName`, the call's input as JSON (`InputJSON`, cut when `InputTruncated`), `TargetRealPath` and `CwdRealPath` (set for a file-edit call the harness could resolve, IMM-2579) and `Suggestions`: each a `PermissionSuggestion`, a rule (`Rule`, `Allow`) a person may apply with their answer, named by its `SuggestionID`.
- `QuestionAsked` has the `RequestID` and its `Questions`, each a `Question` with its text, a short `Header`, whether more than one option may be chosen (`MultiSelect`) and its `Options`, each a `QuestionOption` with a `Label` and a `Description`.
- `PermissionResolved` has the `Outcome` (`PERMISSION_OUTCOME_ALLOWED`, `_DENIED` or `_CANCELLED`) and who answered (`AnsweredBy`: a person, a rule or the timeout).
- `QuestionAnswered` has the `Outcome` (`QUESTION_OUTCOME_ANSWERED` or `_CANCELLED`) and the `Answers`, each a `QuestionResponse`: the options `Selected`, any `Custom` text, `Discuss`, and the `Answer` text the model was given.

A `Snapshot` lists each agent's open ones as `PendingPermissions` and `PendingQuestions`, with a zero `AgentMeta`. Outside a watch, the agents in `GetSession`'s live view show it in their `State`, and the admin `ListActivity` says whether a session is waiting (`ActivitySession.Waiting` and `Detail`).

```go
err := c.Watch(ctx, project, sessionID, client.Handlers{
	PermissionRequested: func(e client.PermissionRequested) error {
		fmt.Println("allow", e.ToolName, "?", e.RequestID)
		return nil
	},
	QuestionAsked: func(e client.QuestionAsked) error {
		for _, q := range e.Questions {
			fmt.Println(q.Header, q.Question)
			for _, o := range q.Options {
				fmt.Println(" -", o.Label, o.Description)
			}
		}
		return nil
	},
})
```

## Answering

This client has no call to answer them yet, so answer in the UI, or call the HTTP endpoints in [docs/sessions.md](../../docs/sessions.md) directly, with the same credential and headers the client sends:

- `POST /api/v1/projects/{project}/sessions/{session}/permissions/{requestID}`, with `{"allow": true}` or `{"allow": false, "message": "why not"}`, and on an allow optionally `"suggestion_ids"` from the request's `Suggestions`. It needs `PermissionPrompts: Answer`.
- `POST /api/v1/projects/{project}/sessions/{session}/permissions/{requestID}/always-allow`, with `{"suggestion_id": "s0"}` (or `{}` for the rule built from the call), allows the call and stores a rule for the whole project (IMM-2417). It needs `PermissionRules: Create`, which a project token does not have. A later call the rule matches runs without a `permission_requested`: the stream shows a `permission_requested` followed at once by a `permission_resolved` with `AnsweredBy` `PERMISSION_ANSWERER_RULE` and the rule in `Rule`.
- `POST /api/v1/projects/{project}/sessions/{session}/questions/{requestID}`, with `{"answers": [{"selected": ["Option label"]}]}`, one entry per question in order, each with `selected`, `custom` text or `discuss`. It needs `AgentMessages: Create`.

Both answer 409 when the request is no longer pending.
