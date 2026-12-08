-- name: CreateSession :one
-- A session starts in the status the caller gives it, normally running;
-- a status change then sets summary and updated_at.
-- image_id and image_reference are the harness image it launches with
-- (IMM-2483): NULL and empty for the stock image of a server with no
-- catalog.
INSERT INTO sessions (id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, single_reply, unattended, image_id, image_reference, subscription_id)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(created_by), sqlc.arg(title), sqlc.arg(harness_kind), sqlc.narg(provider_id), sqlc.arg(provider_name), sqlc.arg(model), sqlc.arg(status), sqlc.arg(single_reply), sqlc.arg(unattended), sqlc.narg(image_id), sqlc.arg(image_reference), sqlc.narg(subscription_id))
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: CreateChildSession :one
-- CreateSession for a session another one started (IMM-2652,
-- IMM-2650). parent_id must be a session of the same project; the
-- child's depth is the parent's plus one, taken in the statement so it
-- cannot be given wrong. No rows: the parent is not in the project. The
-- caller gives the status, image and other launch fields exactly as for a
-- root session, and enforces the caps (fan-out, depth, per-project).
-- profile (IMM-2883) is the launch profile the child runs under, '' for
-- none: it is stored in the same statement as the row, so no child exists
-- without the profile it must be relaunched under. tier, allowed_tools and
-- system_prompt (IMM-2892) are the profile as resolved at dispatch, so a
-- resume reapplies them and does not re-resolve the name.
WITH child AS (
    INSERT INTO sessions (id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, single_reply, unattended, image_id, image_reference,
                               parent_session_id, parent_tool_call_id, depth, subscription_id)
    SELECT sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(created_by), sqlc.arg(title), sqlc.arg(harness_kind), sqlc.narg(provider_id), sqlc.arg(provider_name), sqlc.arg(model), sqlc.arg(status), sqlc.arg(single_reply), sqlc.arg(unattended), sqlc.narg(image_id), sqlc.arg(image_reference),
           par.id, sqlc.narg(parent_tool_call_id), par.depth + 1, sqlc.narg(subscription_id)
    FROM sessions par
    WHERE par.id = sqlc.arg(parent_id) AND par.project_id = sqlc.arg(project_id)
    RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
), prof AS (
    INSERT INTO session_profiles (session_id, profile, tier, allowed_tools, system_prompt)
    SELECT child.id, sqlc.arg(profile)::text, sqlc.arg(profile_tier)::text, sqlc.narg(profile_allowed_tools)::text[], sqlc.arg(profile_system_prompt)::text
    FROM child
    WHERE sqlc.arg(profile)::text <> ''
)
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id FROM child;

-- name: ListSessionParentLinks :many
-- The parent link of each of ids (IMM-2652), for a page of the Activity
-- listing: only the children are returned, a root has no link to give.
SELECT id, parent_session_id, parent_tool_call_id, depth
FROM sessions
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND parent_session_id IS NOT NULL;

-- name: CountSessionChildren :many
-- How many sessions each of ids dispatched, direct children only (IMM-2899):
-- the sub-agents a parent's summary.sub_agents adds to the ones its own
-- harness started. A parent with none has no row.
SELECT parent_session_id, count(*)::bigint AS children
FROM sessions
WHERE parent_session_id = ANY (sqlc.arg(ids)::uuid[])
GROUP BY parent_session_id;

-- name: ListSessionChildren :many
-- The sessions id dispatched, direct children only, oldest first (IMM-2899):
-- the parent's live view shows each as a sub-agent.
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
FROM sessions
WHERE parent_session_id = sqlc.arg(id)
ORDER BY created_at, id;

-- name: GetSession :one
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
FROM sessions
WHERE id = sqlc.arg(id);

-- name: ListSessionsByProject :many
-- Newest first by updated_at; ties on updated_at order by id so pages are
-- stable. A non-null created_by lists only that creator's sessions
-- (a caller with ReadOwn only, IMM-2149), filtered before the page is cut.
-- A non-null participant lists only sessions that person started or
-- joined (IMM-2606, the mine scope).
-- A non-null status lists only sessions in that status (IMM-2406).
-- top_level (IMM-2899) lists only sessions no parent started, so a sub-agent
-- dispatched into its own pod is not a row of its own.
-- A non-null before_updated_at and before_id is the keyset cursor: the rows
-- strictly after that (updated_at, id) in this order. A walk of pages
-- through it never returns a row twice, but a row whose updated_at moves
-- while it sits on a later page can be skipped: it moves ahead of the
-- cursor, past the walk. offset is positional and can repeat or skip rows
-- as well; the server does not accept both at once.
--
-- last_turn_* (IMM-2867): the latest completed turn of an idle session, as in
-- ListActivity: a lateral probe on the (session_id, n) primary key, read
-- backward and stopped at the first row, gated on status = 'idle'.
SELECT sessions.id, sessions.project_id, sessions.created_by, sessions.title, sessions.harness_kind, sessions.provider_id, sessions.provider_name, sessions.model, sessions.status, sessions.summary, sessions.created_at, sessions.updated_at, sessions.generation, sessions.single_reply, sessions.unattended, sessions.idempotency_key, sessions.request_hash, sessions.image_id, sessions.image_reference, sessions.parent_session_id, sessions.parent_tool_call_id, sessions.depth, sessions.subscription_id,
       (lt.ended IS NOT NULL)::boolean AS last_turn_ended, lt.success AS last_turn_success,
       COALESCE(lt.failure, '')::text AS last_turn_failure, COALESCE(lt.error, '')::text AS last_turn_error
FROM sessions
LEFT JOIN LATERAL (
    SELECT true AS ended, lm.success, lm.failure, lm.error
    FROM session_messages lm
    WHERE sessions.status = 'idle'
      AND lm.session_id = sessions.id
      AND NOT lm.queued
      AND lm.turn_id <> ''
      AND lm.completed_at IS NOT NULL
    ORDER BY lm.n DESC
    LIMIT 1
) lt ON true
WHERE project_id = sqlc.arg(project_id)
  AND (sqlc.narg(created_by)::text IS NULL OR created_by = sqlc.narg(created_by)::text)
  AND (sqlc.narg(participant)::text IS NULL OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = sessions.id AND cp.user_id = sqlc.narg(participant)::text AND cp.state = 'joined'))
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (NOT sqlc.arg(top_level)::boolean OR parent_session_id IS NULL)
  AND (sqlc.narg(before_updated_at)::timestamptz IS NULL
       OR updated_at < sqlc.narg(before_updated_at)::timestamptz
       OR (updated_at = sqlc.narg(before_updated_at)::timestamptz AND id > sqlc.narg(before_id)::uuid))
ORDER BY updated_at DESC, id
LIMIT sqlc.arg(row_limit)
OFFSET sqlc.arg(row_offset);

-- name: SetSessionStatus :one
-- status is the new state and summary its summary; updated_at is bumped so
-- the session's place in the project listing moves to now. It is
-- fenced (IMM-2129): it applies only while the row still has generation,
-- the one the writing run was launched under, and a superseded run gets no
-- rows.
UPDATE sessions
SET status = sqlc.arg(status),
    summary = sqlc.narg(summary),
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND generation = sqlc.arg(generation)
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: ResumeSession :one
-- Claims an ended session for a resume (IMM-2010): only an idle or
-- interrupted one moves back to running, so of two requests racing to
-- resume it exactly one gets the row; the other gets no rows. summary is
-- left as it was: the resumed run carries it forward. The claim takes the
-- next generation (IMM-2129), so every write of a run launched under an
-- earlier one is refused from now on.
UPDATE sessions
SET status = 'running',
    generation = generation + 1,
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND status IN ('idle', 'interrupted')
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: UnclaimSession :execrows
-- Gives back a claim ResumeSession made when the resume cannot launch
-- (IMM-2129): the row goes back to status and to the generation before the
-- claim, so a run still holding that generation (an old API's harness still
-- alive during a rollout) keeps writing. The summary is left alone: the
-- claim did not change it, and the row's is never older than one read
-- before the claim. Only the claim's own generation is given back; 0 rows
-- means something claimed or swept the row since.
UPDATE sessions
SET status = sqlc.arg(status),
    generation = generation - 1,
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND generation = sqlc.arg(generation)
  AND generation > 1;

-- name: MarkRunningSessionsInterrupted :execrows
-- A server that restarts mid-session cannot finish its sessions;
-- on the next start every session still running is marked interrupted,
-- or failed when it is single-reply (IMM-2222), since nothing can resume
-- one. Returns how many were. Each takes the next generation (IMM-2129): during a
-- rollout the old server may still be running them, and its writes must not
-- overwrite the interrupted status or the events of a later resume.
-- A session it interrupts also gets summary.end_reason 'rollout'
-- (IMM-2635), the recorded cause a relaunch reads to keep the permission
-- mode; a single-reply one fails and keeps its summary, unless it is queued
-- with a message still unsent: that one waited in its provider's line and
-- had no pod yet (IMM-2438), so it is interrupted like the others and the
-- next server relaunches it in its place. A child
-- (IMM-2652, a session another one started) fails too while it is still
-- single-reply (IMM-3101): its parent's run died with the server and takes
-- the child's tool call with it, so such a child left running is an
-- orphan and nothing can resume it. A child that is no longer
-- single-reply (one IMM-3101 reopened, migration 000107 restores them)
-- is interrupted like any other session. A summary that is
-- not a JSON object (SQL NULL, JSON null, a scalar or an array) is replaced
-- by one holding only the reason, so no stored value can fail the sweep.
UPDATE sessions c
SET status = CASE WHEN c.single_reply AND (c.parent_session_id IS NOT NULL OR NOT (
                       c.status = 'queued' AND EXISTS (SELECT 1 FROM session_messages m WHERE m.session_id = c.id AND m.queued)))
                  THEN 'failed' ELSE 'interrupted' END,
    summary = CASE WHEN c.single_reply AND (c.parent_session_id IS NOT NULL OR NOT (
                         c.status = 'queued' AND EXISTS (SELECT 1 FROM session_messages m WHERE m.session_id = c.id AND m.queued)))
                   THEN c.summary
                   ELSE jsonb_set(CASE WHEN jsonb_typeof(c.summary) = 'object' THEN c.summary ELSE '{}'::jsonb END,
                                '{end_reason}', '"rollout"') END,
    generation = c.generation + 1,
    updated_at = now()
WHERE c.status IN ('running', 'queued');

-- name: InsertSessionMessage :execrows
-- A message is written when the server accepts it, sent_at being that
-- time, whether it is sent to the harness at once or queued behind a turn
-- or for a provider slot (IMM-2017); its turn id is set by
-- StartSessionMessage when its turn starts and the rest of its turn
-- fields by CompleteSessionMessage once the turn completes, while
-- ConsumeSessionMessage records when the agent took it in; a message
-- that never reached the agent keeps none. Fenced like
-- AppendSessionEvents: 0 rows when the run has been superseded.
-- created_by is who sent it: a user's OIDC subject or token:<name>.
-- output_schema is the JSON Schema it asked its reply to match (IMM-2191),
-- NULL for an unstructured message. It is queued until the agent reads it
-- (ConsumeSessionMessage) or its turn completes (IMM-2209).
-- temperature is its turn's sampling temperature (IMM-2219), NULL for
-- the provider's default.
-- fresh says its turn sees none of the session's earlier turns (IMM-2221).
-- attachments lists its attachments (IMM-2220), NULL for none.
-- idempotency_key and request_hash are its key (IMM-2218), both NULL for a
-- message sent without one.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at, created_by, output_schema, queued, temperature, fresh, attachments,
                                   idempotency_key, request_hash)
SELECT fence.id, sqlc.arg(n), sqlc.arg(prompt_id), sqlc.arg(prompt), sqlc.arg(sent_at), sqlc.arg(created_by), sqlc.narg(output_schema), true, sqlc.narg(temperature), sqlc.arg(fresh), sqlc.narg(attachments),
       sqlc.narg(idempotency_key), sqlc.narg(request_hash)
FROM fence;

-- name: CompleteSessionMessage :execrows
-- Sets the turn a message was answered with once that turn completes:
-- whether it succeeded, its error, and for a structured message its
-- structured reply or why it has none (IMM-2191), and its reply text
-- (IMM-2212). Fenced like
-- AppendSessionEvents: 0 rows when the run has been superseded (or the
-- message was never stored).
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
UPDATE session_messages m
SET turn_id = sqlc.arg(turn_id),
    completed_at = sqlc.narg(completed_at),
    success = sqlc.narg(success),
    error = sqlc.arg(error),
    failure = sqlc.arg(failure),
    structured_output = sqlc.narg(structured_output),
    reply = sqlc.arg(reply),
    queued = false
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n);

-- name: ConsumeSessionMessage :execrows
-- Records when the agent took a message in (IMM-2209), once: the
-- harness's PromptConsumed, or its turn starting from a harness that does
-- not send one. It is no longer queued. Fenced like
-- AppendSessionEvents: 0 rows when the run has been superseded, the
-- message was never stored, or it was already consumed.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
UPDATE session_messages m
SET consumed_at = sqlc.arg(consumed_at),
    queued = false
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n)
  AND m.consumed_at IS NULL;

-- name: UnqueueSessionMessages :execrows
-- A session a person stopped, or one that failed, sends nothing more
-- (IMM-2209): its messages still queued are no longer, and show as never
-- sent. Fenced like AppendSessionEvents.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
UPDATE session_messages m
SET queued = false
FROM fence
WHERE m.session_id = fence.id
  AND m.queued;

-- name: ListSessionsWithQueuedMessages :many
-- The idle or interrupted sessions with a message still queued
-- (IMM-2209): each resumes to send it, after a redirect, a deadline
-- or a server restart stopped its harness first. A single-reply one
-- (IMM-2222) is listed only when interrupted, which for one is the
-- state of a session that was still waiting in its provider's
-- line for a pod and had none yet (IMM-2438): the sweep keeps it for the
-- next server instead of failing it, and nothing else leaves a single-reply
-- one interrupted. Ordered by when each session's oldest queued message
-- was accepted, which is the order of the provider's line, so the line a
-- restart rebuilds is the line the last server had.
SELECT c.id
FROM sessions c
JOIN session_messages m ON m.session_id = c.id
WHERE c.status IN ('idle', 'interrupted')
  AND (NOT c.single_reply OR c.status = 'interrupted')
  AND m.queued
GROUP BY c.id
ORDER BY MIN(m.sent_at), c.id;

-- name: StartSessionMessage :execrows
-- Records the turn a message started, once the harness says TurnStarted
-- for it (IMM-2017), so a stored message with a turn id reached the
-- harness and one without never did, whether or not its turn completed.
-- Only an empty turn id is set. Fenced like AppendSessionEvents: 0
-- rows when the run has been superseded (or the message was never stored).
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
UPDATE session_messages m
SET turn_id = sqlc.arg(turn_id)
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n)
  AND m.turn_id = '';

-- name: ListSessionMessages :many
-- The messages of one session, in the order they were sent.
-- The columns added by later ALTERs come last, in the order they were
-- added, so the row is sqlc.SessionMessage.
SELECT session_id, n, prompt_id, prompt, sent_at, turn_id, completed_at, success, created_by,
       output_schema, structured_output, error, failure, reply, consumed_at, queued, temperature, fresh, attachments,
       idempotency_key, request_hash, priority
FROM session_messages
WHERE session_id = sqlc.arg(session_id)
ORDER BY n;

-- name: ListSessionMessagesSince :many
-- The messages of one session from the one with prompt id since on, in
-- the order they were sent (IMM-2456): what a poll for one turn's reply
-- reads instead of the whole history. The cursor message itself comes
-- first, so a since that names no message of this session (another
-- session's prompt id, say) returns no rows: the subquery is NULL and
-- n >= NULL holds for none. Same columns as ListSessionMessages.
SELECT m.session_id, m.n, m.prompt_id, m.prompt, m.sent_at, m.turn_id, m.completed_at, m.success, m.created_by,
       m.output_schema, m.structured_output, m.error, m.failure, m.reply, m.consumed_at, m.queued, m.temperature, m.fresh, m.attachments,
       m.idempotency_key, m.request_hash, m.priority
FROM session_messages m
WHERE m.session_id = sqlc.arg(session_id)
  AND m.n >= (SELECT min(s.n)
            FROM session_messages s
            WHERE s.session_id = sqlc.arg(session_id)
              AND s.prompt_id = sqlc.arg(since))
ORDER BY m.n;

-- name: ListQueuedMessageSenders :many
-- Who sent each still-queued message of one session (IMM-2027): what a
-- redirect and the can_redirect flag check for a caller who may change only
-- its own requests, without reading the whole history.
SELECT created_by
FROM session_messages
WHERE session_id = sqlc.arg(session_id)
  AND queued;

-- name: SetSessionMessagePriority :execrows
-- Moves a still-queued message up the queue (IMM-2025, "process next"): the
-- run sends the unsent message with the highest priority first, then by n,
-- and a resume keeps that order because the priority is stored. Fenced
-- like AppendSessionEvents: 0 rows when the run has been superseded,
-- the message is not stored (yet) or is no longer queued.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
UPDATE session_messages m
SET priority = sqlc.arg(priority)
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n)
  AND m.queued;

-- name: PrioritizeSessionMessage :execrows
-- "Process next" for a session no run on this server holds (IMM-2025):
-- an idle or interrupted one that waits to resume with its messages
-- queued. The message goes above every queued message of the session.
-- The share lock on the session row makes it exclusive with
-- ResumeSession's claim, so the resume either reads the new priority
-- or this finds the session running and changes nothing (0 rows, as
-- for a message that is not queued).
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.status IN ('idle', 'interrupted')
    FOR SHARE
)
UPDATE session_messages m
SET priority = (
    SELECT coalesce(max(q.priority), 0) + 1
    FROM session_messages q
    WHERE q.session_id = m.session_id
      AND q.queued
)
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n)
  AND m.queued;

-- name: CancelQueuedSessionMessage :execrows
-- Cancels one queued message of a session no run on this server holds
-- (IMM-2786): an idle or interrupted one that waits to resume with its
-- messages queued. The row stays, settled as failed with failure
-- 'cancelled', so the history and the numbering keep it and it is never
-- sent. The share lock on the session row makes it exclusive with
-- ResumeSession's claim, so the resume either skips the message or this
-- finds the session running and changes nothing (0 rows, as for a message
-- that is not queued).
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.status IN ('idle', 'interrupted')
    FOR SHARE
)
UPDATE session_messages m
SET queued = false,
    completed_at = sqlc.arg(completed_at),
    success = false,
    error = sqlc.arg(error),
    failure = 'cancelled'
FROM fence
WHERE m.session_id = fence.id
  AND m.n = sqlc.arg(n)
  AND m.queued
  AND m.completed_at IS NULL;

-- name: AppendSessionEvents :execrows
-- A batch of a run's events in one round trip: the i-th event is seqs[i],
-- received_ats[i], kinds[i] and events[i] (JSON text). It is fenced
-- (IMM-2129): the batch is stored only while the session still has
-- generation, the one the writing run was launched under, and 0 rows means
-- the run has been superseded. The FOR SHARE lock is what makes the fence
-- hold against a concurrent claim: ResumeSession's UPDATE waits for a
-- batch that locked the row first, and so reads the last seq after it; a
-- batch that comes after the claim re-reads the row, sees the new
-- generation and stores nothing. So a superseded run can never take a seq
-- the new run numbers from.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
    FOR SHARE
)
INSERT INTO session_events (session_id, seq, received_at, kind, event)
SELECT fence.id, e.seq, e.received_at, e.kind, e.event::jsonb
FROM fence,
     ROWS FROM (unnest(sqlc.arg(seqs)::bigint[]), unnest(sqlc.arg(received_ats)::timestamptz[]),
                unnest(sqlc.arg(kinds)::text[]), unnest(sqlc.arg(events)::text[])) AS e(seq, received_at, kind, event);

-- name: ListSessionEventsAfter :many
-- Cursor paging: the events of one session after seq, in seq order.
SELECT session_id, seq, received_at, kind, event
FROM session_events
WHERE session_id = sqlc.arg(session_id)
  AND seq > sqlc.arg(after)
ORDER BY seq
LIMIT sqlc.arg(row_limit);

-- name: ListSessionEventsBefore :many
-- One stretch of a session's history, newest first (IMM-2585): the
-- events before_seq whose received_at is within window_seconds of the newest
-- event before before_seq (the anchor), at most row_limit of them. The anchor
-- is the newest event that exists before before_seq, so an idle gap costs
-- nothing: the stretch is measured from the last event before the gap, not
-- from before_seq's own time. The floor is the seq of the newest event at or
-- before anchor - window (0 when none, so the stretch reaches the first
-- event); it is found by session_events_history_received_idx (migration
-- 000056, partial: no heartbeats), and the events themselves are a range of
-- session_events_history_seq_idx (000056), so the query
-- reads at most row_limit rows and never the session's whole history.
-- No rows when nothing is stored before before_seq.
-- Heartbeats are not history (IMM-2830): a running harness stores one every
-- few seconds, so a session left running for hours holds thousands of them
-- after its last message, and counting them filled the newest stretch (and
-- every stretch back) with events a reader never sees. They are left out of
-- the anchor, the floor and the rows; the forward read and the stream still
-- carry them.
WITH anchor AS (
    SELECT a.received_at
    FROM session_events a
    WHERE a.session_id = sqlc.arg(session_id)
      AND a.seq < sqlc.arg(before_seq)
      AND a.kind <> 'heartbeat'
    ORDER BY a.seq DESC
    LIMIT 1
), floor AS (
    SELECT COALESCE((
        SELECT f.seq
        FROM session_events f, anchor
        WHERE f.session_id = sqlc.arg(session_id)
          AND f.seq < sqlc.arg(before_seq)
          AND f.kind <> 'heartbeat'
          AND f.received_at <= anchor.received_at - (sqlc.arg(window_seconds)::bigint * interval '1 second')
        ORDER BY f.received_at DESC, f.seq DESC
        LIMIT 1
    ), 0)::bigint AS seq
)
SELECT e.session_id, e.seq, e.received_at, e.kind, e.event
FROM session_events e, floor
WHERE e.session_id = sqlc.arg(session_id)
  AND e.seq < sqlc.arg(before_seq)
  AND e.seq > floor.seq
  AND e.kind <> 'heartbeat'
ORDER BY e.seq DESC
LIMIT sqlc.arg(row_limit);

-- name: SessionHasEventsBefore :one
-- Whether a session has an event stored before seq (IMM-2585): the
-- "Beginning of session" marker shows when it has none. A primary key probe.
-- Heartbeats do not count (IMM-2830), as in ListSessionEventsBefore: older
-- history that is only heartbeats is none.
SELECT EXISTS (
    SELECT 1
    FROM session_events
    WHERE session_id = sqlc.arg(session_id)
      AND seq < sqlc.arg(before_seq)
      AND kind <> 'heartbeat'
)::boolean AS has_older;

-- name: LastSessionEventSeq :one
-- The highest seq stored for a session, 0 when it has none: a resumed
-- run numbers its events after it.
SELECT COALESCE(MAX(seq), 0)::bigint AS last_seq
FROM session_events
WHERE session_id = sqlc.arg(session_id);

-- name: LatestSessionContextUsage :one
-- The newest stored context_usage event of a session (IMM-2455), for
-- the session read. The kind is a literal, not a parameter, so the
-- planner can prove the partial index session_events_context_usage_idx
-- (migration 000008) applies under a generic plan too.
SELECT seq, received_at, event
FROM session_events
WHERE session_id = $1
  AND kind = 'context_usage'
ORDER BY seq DESC
LIMIT 1;

-- name: LastEndedSessionTurn :one
-- The latest completed turn of a session (IMM-2867), for the session read's
-- last_turn_failed: the highest-n stored message that is not queued and has
-- a turn that completed. A message cancelled before it was sent has no
-- turn_id, so it is not a turn. The (session_id, n) primary key is read
-- backward, so it stops at the first row. No row: the session has had no
-- completed turn.
SELECT success, failure, error
FROM session_messages
WHERE session_id = sqlc.arg(session_id)
  AND NOT queued
  AND turn_id <> ''
  AND completed_at IS NOT NULL
ORDER BY n DESC
LIMIT 1;

-- name: ListActivity :many
-- The admin Activity listing (IMM-2153): sessions across every
-- project, each with its project and organization, newest first by
-- updated_at with id breaking ties so pages are stable. statuses is the
-- status set to list (the handler defaults it to the live ones); each
-- other filter applies only when given (non-null): the organization, the
-- project, the one session (IMM-2187's full view), the exact model, and
-- updated_at at or after updated_since.
--
-- dismissed (IMM-2618): true lists only sessions whose person moved them
-- to History (a row of session_dismissals not older than the
-- session's updated_at), false only the others; null lists both. The
-- two fixed-status variants below do not take it: their statuses are open
-- ones, which are never dismissed.
--
-- The readable set (IMM-2251): a session is listed only in a project the
-- caller reads sessions in. all_projects lifts the limit (a global
-- binding that grants the permission); else the project must be in
-- readable_project_ids or its organization in readable_organization_ids.
-- The limit is in the WHERE, not applied to the page afterwards, so rows
-- the caller may not read never use up the page.
--
-- mine (IMM-2606): only the sessions the viewer is in: the one they started
-- or one they joined (session_participants, state joined, which an
-- owner row is). A session a project token started has no owner row, so it
-- is never mine. ListRunningActivity and ListOpenActivity take it too, in
-- the WHERE of the live part and inside the idle part's LATERAL, so the
-- cap of 200 idle is of the viewer's own.
--
-- unread (IMM-2505): the viewer's own marker (session_reads, keyed by
-- viewer, their subject) is behind a stored event that is the agent's
-- output or asks for the person: a message, a completed turn, a permission
-- request, a question or a provider error. Heartbeats, usage and the like
-- are not content, and a running harness stores a heartbeat every few
-- seconds, so counting them would leave every idle session unread. Every
-- stored event is the agent's, never the person's, so a session the
-- viewer has never opened is unread when it has any such event stored after
-- session_read_cutoff (migration 000017, IMM-2538: activity from before
-- read markers existed counts as read). The test
-- is an EXISTS on the (session_id, seq) primary key of
-- session_events, so it reads only the events after the marker.
--
-- participant_count (IMM-2713): the people in the session, the starter
-- included: its session_participants rows in state invited or joined. A
-- pending invitation counts, so a session shared with someone who has not
-- yet joined already reads as shared; one who left or dismissed does not.
-- It is a correlated count on the (session_id, user_id) primary key, in the
-- same statement, so a page costs no further query. A session a project
-- token started has no owner row, so the starter (the token) is counted as
-- one: a Project Manager can invite people into it (mayInvite), and an
-- invitee there must make it shared. More than one is shared.
--
-- The image (IMM-2495): the catalog row the session launched with, or
-- the builtin stock row for a session started before images could be
-- chosen (image_id NULL, which runs the stock image). image_name is empty
-- when the catalog row has since been deleted: image_id has no foreign key.
-- harness_images is the instance's small catalog, read through its primary
-- key or its one builtin row, so the join adds no scan of sessions.
SELECT c.id, c.project_id, c.created_by, c.title, c.harness_kind, c.provider_id, c.provider_name, c.model, c.status, c.summary, c.created_at, c.updated_at, c.single_reply,
       p.slug AS project_slug, p.name AS project_name,
       o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name,
       c.image_id, COALESCE(hi.name, '')::text AS image_name,
       ((SELECT count(*) FROM session_participants sp WHERE sp.session_id = c.id AND sp.state IN ('invited', 'joined')) + CASE WHEN EXISTS (SELECT 1 FROM session_participants so WHERE so.session_id = c.id AND so.role = 'owner') THEN 0 ELSE 1 END)::int AS participant_count,
       EXISTS (
           SELECT 1 FROM session_events ev
           WHERE ev.session_id = c.id
             AND ev.kind IN ('message', 'turn_completed', 'permission_requested', 'question_asked', 'provider_error')
             AND ev.received_at > (SELECT rc.cutoff FROM session_read_cutoff rc)
             AND ev.seq > COALESCE((SELECT cr.seq FROM session_reads cr
                                    WHERE cr.user_id = sqlc.arg(viewer)::text AND cr.session_id = c.id), 0)
       ) AS unread,
       (lt.ended IS NOT NULL)::boolean AS last_turn_ended, lt.success AS last_turn_success,
       COALESCE(lt.failure, '')::text AS last_turn_failure, COALESCE(lt.error, '')::text AS last_turn_error
FROM sessions c
JOIN projects p ON p.id = c.project_id
JOIN organizations o ON o.id = p.organization_id
LEFT JOIN harness_images hi ON hi.id = c.image_id OR (c.image_id IS NULL AND hi.builtin)
LEFT JOIN LATERAL (
    SELECT true AS ended, lm.success, lm.failure, lm.error
    FROM session_messages lm
    WHERE c.status = 'idle'
      AND lm.session_id = c.id
      AND NOT lm.queued
      AND lm.turn_id <> ''
      AND lm.completed_at IS NOT NULL
    ORDER BY lm.n DESC
    LIMIT 1
) lt ON true
WHERE c.status = ANY (sqlc.arg(statuses)::text[])
  AND (sqlc.arg(all_projects)::bool
       OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
       OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND (sqlc.narg(project_id)::uuid IS NULL OR c.project_id = sqlc.narg(project_id)::uuid)
  AND (sqlc.narg(session_id)::uuid IS NULL OR c.id = sqlc.narg(session_id)::uuid)
  AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
  AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
  AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
  AND (sqlc.narg(dismissed)::bool IS NULL OR sqlc.narg(dismissed)::bool = EXISTS (
           SELECT 1 FROM session_dismissals dm
           WHERE dm.session_id = c.id AND dm.dismissed_at >= c.updated_at))
ORDER BY c.updated_at DESC, c.id
LIMIT sqlc.arg(row_limit)
OFFSET sqlc.arg(row_offset);

-- name: ListRunningActivity :many
-- ListActivity for the Sessions dashboard (IMM-2495): the statuses fixed to
-- running and queued, as constants, with the same columns, readable set,
-- filters and order. It exists for its plan. pgx caches prepared
-- statements, so after five runs Postgres may use the generic plan, made
-- without the parameters' values, and for ListActivity's
-- status = ANY($1) it cannot know how many rows the array matches: it
-- estimates most of the table and scans it. With the statuses as constants
-- the generic plan estimates the running rows from the column's statistics
-- and reads sessions_status_updated_at (migration 000015), as the
-- custom plan does. TestListActivityUsesTheStatusIndex pins both plans.
-- Keep it in step with ListActivity: TestListRunningActivityMatchesListActivity.
SELECT c.id, c.project_id, c.created_by, c.title, c.harness_kind, c.provider_id, c.provider_name, c.model, c.status, c.summary, c.created_at, c.updated_at, c.single_reply,
       p.slug AS project_slug, p.name AS project_name,
       o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name,
       c.image_id, COALESCE(hi.name, '')::text AS image_name,
       ((SELECT count(*) FROM session_participants sp WHERE sp.session_id = c.id AND sp.state IN ('invited', 'joined')) + CASE WHEN EXISTS (SELECT 1 FROM session_participants so WHERE so.session_id = c.id AND so.role = 'owner') THEN 0 ELSE 1 END)::int AS participant_count,
       EXISTS (
           SELECT 1 FROM session_events ev
           WHERE ev.session_id = c.id
             AND ev.kind IN ('message', 'turn_completed', 'permission_requested', 'question_asked', 'provider_error')
             AND ev.received_at > (SELECT rc.cutoff FROM session_read_cutoff rc)
             AND ev.seq > COALESCE((SELECT cr.seq FROM session_reads cr
                                    WHERE cr.user_id = sqlc.arg(viewer)::text AND cr.session_id = c.id), 0)
       ) AS unread,
       (lt.ended IS NOT NULL)::boolean AS last_turn_ended, lt.success AS last_turn_success,
       COALESCE(lt.failure, '')::text AS last_turn_failure, COALESCE(lt.error, '')::text AS last_turn_error
FROM sessions c
JOIN projects p ON p.id = c.project_id
JOIN organizations o ON o.id = p.organization_id
LEFT JOIN harness_images hi ON hi.id = c.image_id OR (c.image_id IS NULL AND hi.builtin)
LEFT JOIN LATERAL (
    SELECT true AS ended, lm.success, lm.failure, lm.error
    FROM session_messages lm
    WHERE c.status = 'idle'
      AND lm.session_id = c.id
      AND NOT lm.queued
      AND lm.turn_id <> ''
      AND lm.completed_at IS NOT NULL
    ORDER BY lm.n DESC
    LIMIT 1
) lt ON true
WHERE c.status IN ('running', 'queued')
  AND (sqlc.arg(all_projects)::bool
       OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
       OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND (sqlc.narg(project_id)::uuid IS NULL OR c.project_id = sqlc.narg(project_id)::uuid)
  AND (sqlc.narg(session_id)::uuid IS NULL OR c.id = sqlc.narg(session_id)::uuid)
  AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
  AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
  AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
ORDER BY c.updated_at DESC, c.id
LIMIT sqlc.arg(row_limit)
OFFSET sqlc.arg(row_offset);

-- name: ListOpenActivity :many
-- ListActivity for the Sessions dashboard's open sessions (IMM-2505):
-- those not ended or stopped: running, queued and idle, as constants, for
-- the reason ListRunningActivity gives. failed and interrupted are
-- outcomes, not open sessions. Same columns, readable set and filters.
--
-- Live sessions are never pushed off the list by idle ones (IMM-2538).
-- Nothing ends an idle session but a person, so idle grows without
-- bound while a running one is few, and a single list ordered by
-- updated_at let a long turn with a stale updated_at fall behind recent
-- idle ones and off the page. So the rows come from two parts, each read
-- through an index in its own order and bounded by a constant: the live
-- part (running and queued, up to 1000, through sessions_status_updated_at)
-- and the idle part (the 200 most recent idle). The idle part asks each
-- project the caller reads for its own 200 most recent idle sessions
-- (a LATERAL on sessions_status_project_updated_at, migration 000018),
-- then keeps the 200 newest of those: a cap after a filter is cheap only if
-- the rows come out in order, and the generic plan cannot see the filter's
-- values, so a single scan with the readable set in its WHERE was estimated
-- at 7 rows of 12000 and planned as a table scan (pipeline 1209). The result lists the live part first,
-- newest first, then the idle part, newest first, and row_limit and
-- row_offset page that. An idle session older than the 200 most recent is
-- not listed here (ask for status=idle through ListActivity). The caps are
-- constants, not row_limit, so the generic plan of a cached statement,
-- which cannot see the limit, still reads the index for a known number of
-- rows. Keep it in step with ListActivity:
-- TestListOpenActivityMatchesListActivity.
WITH live AS (
    SELECT c.id, c.project_id, c.created_by, c.title, c.harness_kind, c.provider_id, c.provider_name, c.model, c.status, c.summary, c.created_at, c.updated_at, c.single_reply, c.image_id,
           p.slug AS project_slug, p.name AS project_name,
           o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name
    FROM sessions c
    JOIN projects p ON p.id = c.project_id
    JOIN organizations o ON o.id = p.organization_id
    WHERE c.status IN ('running', 'queued')
      AND (sqlc.arg(all_projects)::bool
           OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
           OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
      AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
      AND (sqlc.narg(project_id)::uuid IS NULL OR c.project_id = sqlc.narg(project_id)::uuid)
      AND (sqlc.narg(session_id)::uuid IS NULL OR c.id = sqlc.narg(session_id)::uuid)
      AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
      AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
      AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
    ORDER BY c.updated_at DESC, c.id
    LIMIT 1000
),
idle AS (
    SELECT c.id, c.project_id, c.created_by, c.title, c.harness_kind, c.provider_id, c.provider_name, c.model, c.status, c.summary, c.created_at, c.updated_at, c.single_reply, c.image_id,
           p.slug AS project_slug, p.name AS project_name,
           o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name
    FROM projects p
    JOIN organizations o ON o.id = p.organization_id
    CROSS JOIN LATERAL (
        SELECT c.id, c.project_id, c.created_by, c.title, c.harness_kind, c.provider_id, c.provider_name, c.model, c.status, c.summary, c.created_at, c.updated_at, c.single_reply, c.image_id
        FROM sessions c
        WHERE c.status = 'idle'
          AND c.project_id = p.id
          AND (sqlc.narg(session_id)::uuid IS NULL OR c.id = sqlc.narg(session_id)::uuid)
          AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
          AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
          AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
        ORDER BY c.updated_at DESC, c.id
        LIMIT 200
    ) c
    WHERE (sqlc.arg(all_projects)::bool
           OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
           OR p.id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
      AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
      AND (sqlc.narg(project_id)::uuid IS NULL OR p.id = sqlc.narg(project_id)::uuid)
    ORDER BY c.updated_at DESC, c.id
    LIMIT 200
),
open AS (
    SELECT * FROM live
    UNION ALL
    SELECT * FROM idle
)
SELECT open.id, open.project_id, open.created_by, open.title, open.harness_kind, open.provider_id, open.provider_name, open.model, open.status, open.summary, open.created_at, open.updated_at, open.single_reply,
       open.project_slug, open.project_name,
       open.organization_id, open.organization_slug, open.organization_name,
       open.image_id, COALESCE(hi.name, '')::text AS image_name,
       ((SELECT count(*) FROM session_participants sp WHERE sp.session_id = open.id AND sp.state IN ('invited', 'joined')) + CASE WHEN EXISTS (SELECT 1 FROM session_participants so WHERE so.session_id = open.id AND so.role = 'owner') THEN 0 ELSE 1 END)::int AS participant_count,
       EXISTS (
           SELECT 1 FROM session_events ev
           WHERE ev.session_id = open.id
             AND ev.kind IN ('message', 'turn_completed', 'permission_requested', 'question_asked', 'provider_error')
             AND ev.received_at > (SELECT rc.cutoff FROM session_read_cutoff rc)
             AND ev.seq > COALESCE((SELECT cr.seq FROM session_reads cr
                                    WHERE cr.user_id = sqlc.arg(viewer)::text AND cr.session_id = open.id), 0)
       ) AS unread,
       (lt.ended IS NOT NULL)::boolean AS last_turn_ended, lt.success AS last_turn_success,
       COALESCE(lt.failure, '')::text AS last_turn_failure, COALESCE(lt.error, '')::text AS last_turn_error
FROM open
LEFT JOIN harness_images hi ON hi.id = open.image_id OR (open.image_id IS NULL AND hi.builtin)
LEFT JOIN LATERAL (
    SELECT true AS ended, lm.success, lm.failure, lm.error
    FROM session_messages lm
    WHERE open.status = 'idle'
      AND lm.session_id = open.id
      AND NOT lm.queued
      AND lm.turn_id <> ''
      AND lm.completed_at IS NOT NULL
    ORDER BY lm.n DESC
    LIMIT 1
) lt ON true
ORDER BY (open.status = 'idle'), open.updated_at DESC, open.id
LIMIT sqlc.arg(row_limit)
OFFSET sqlc.arg(row_offset);

-- name: CountActivityByOrganization :many
-- The Activity counts for the Admin (IMM-2252, design 2.7): one row per
-- organization and session status, with no per-session field. An
-- organization the caller reads in full is left out (all_projects, or its
-- id in readable_organization_ids), and in the rest the projects the
-- caller reads are left out (readable_project_ids), so what is counted is
-- exactly what /activity does not list. An organization with no
-- session is still returned, once, with a NULL status and a zero
-- total. running, queued and idle are counted as they are now; any other status
-- only from updated_since on. organization_id narrows to one.
SELECT o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name,
       c.status AS status, count(c.id)::bigint AS total
FROM organizations o
LEFT JOIN projects p ON p.organization_id = o.id
     AND NOT (p.id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
LEFT JOIN sessions c ON c.project_id = p.id
     AND (c.status IN ('running', 'queued', 'idle') OR c.updated_at >= sqlc.arg(updated_since)::timestamptz)
WHERE NOT o.is_install
  AND NOT sqlc.arg(all_projects)::bool
  AND NOT (o.id = ANY (sqlc.arg(readable_organization_ids)::uuid[]))
  AND (sqlc.narg(organization_id)::uuid IS NULL OR o.id = sqlc.narg(organization_id)::uuid)
GROUP BY o.id, o.slug, o.name, c.status
ORDER BY o.name, o.id, c.status;

-- name: ListLiveActivityScope :many
-- The live sessions the Activity counts cover (IMM-2252): the id and
-- organization of each running, queued or idle one, in the same scope as
-- CountActivityByOrganization. The ids are read inside the handler, to ask
-- the hub for the live view of those in flight on this server; they are
-- never returned to a caller.
SELECT c.id, p.organization_id
FROM sessions c
JOIN projects p ON p.id = c.project_id
WHERE c.status IN ('running', 'queued', 'idle')
  AND NOT sqlc.arg(all_projects)::bool
  AND NOT (p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[]))
  AND NOT (c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid);

-- name: CountActivityByStatus :many
-- The sessions pane's per-state counts (IMM-2947): how many sessions the caller
-- reads are in each stored status, under the listing's own filters
-- (organization, project, model, updated_since, mine, dismissed) and the same
-- readable set as ListActivity, but with no status, session or page, so a
-- chip's count is the size of the list that chip would show. The readable
-- predicate and every filter are written as in ListActivity on purpose; the
-- permission and isolation tests call this query directly.
--
-- The readable set and the project filters are one subselect over projects
-- (small), and sessions is reached by project_id, so the generic plan a prepared
-- statement may switch to reads sessions_project_id_updated_at for the readable
-- projects only. As a join with the readable set in its WHERE, that plan
-- visited every project and filtered afterwards, reading the whole table
-- (measured: 20686 buffers against 74). TestCountActivityByStatusUsesAnIndex
-- pins both plans.
SELECT c.status AS status, count(*)::bigint AS total
FROM sessions c
WHERE c.project_id IN (
        SELECT p.id FROM projects p
        WHERE (sqlc.arg(all_projects)::bool
               OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
               OR p.id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
          AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
          AND (sqlc.narg(project_id)::uuid IS NULL OR p.id = sqlc.narg(project_id)::uuid))
  AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
  AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
  AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
  AND (sqlc.narg(dismissed)::bool IS NULL OR sqlc.narg(dismissed)::bool = EXISTS (
           SELECT 1 FROM session_dismissals dm
           WHERE dm.session_id = c.id AND dm.dismissed_at >= c.updated_at))
GROUP BY c.status;

-- name: ListLiveActivityIDs :many
-- The ids of the live sessions CountActivityByStatus counts (IMM-2947), for the
-- handler to ask the hub which of them are waiting, lost or stopping. Same
-- readable set and filters; never returned to a caller.
SELECT c.id
FROM sessions c
JOIN projects p ON p.id = c.project_id
WHERE c.status IN ('running', 'queued', 'idle')
  AND (sqlc.arg(all_projects)::bool
       OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
       OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND (sqlc.narg(project_id)::uuid IS NULL OR c.project_id = sqlc.narg(project_id)::uuid)
  AND (sqlc.narg(model)::text IS NULL OR c.model = sqlc.narg(model)::text)
  AND (sqlc.narg(updated_since)::timestamptz IS NULL OR c.updated_at >= sqlc.narg(updated_since)::timestamptz)
  AND (NOT sqlc.arg(mine)::bool OR EXISTS (SELECT 1 FROM session_participants cp WHERE cp.session_id = c.id AND cp.user_id = sqlc.arg(viewer)::text AND cp.state = 'joined'))
  AND (sqlc.narg(dismissed)::bool IS NULL OR sqlc.narg(dismissed)::bool = EXISTS (
           SELECT 1 FROM session_dismissals dm
           WHERE dm.session_id = c.id AND dm.dismissed_at >= c.updated_at));

-- name: InsertSessionAttachment :exec
-- Keeps an attachment's bytes, fetched when the server accepted its
-- message (IMM-2220), until no queued message needs them
-- (DeleteSpentSessionAttachments).
INSERT INTO session_attachments (id, session_id, media_type, data)
VALUES (sqlc.arg(id), sqlc.arg(session_id), sqlc.arg(media_type), sqlc.arg(data));

-- name: DeleteSessionAttachments :execrows
-- Deletes attachments fetched for a message the server then refused
-- (IMM-2220), among ids, but never one a stored message names: a request
-- that gave up waiting may have handed its message to a run that stored it
-- after all, and then those bytes are the message's.
DELETE FROM session_attachments i
WHERE i.session_id = sqlc.arg(session_id)
  AND i.id = ANY(sqlc.arg(ids)::uuid[])
  AND NOT EXISTS (
      SELECT 1 FROM session_messages m
      WHERE m.session_id = i.session_id
        AND m.attachments @> jsonb_build_array(jsonb_build_object('id', i.id::text)));

-- name: SessionAttachmentBytes :one
-- The bytes of the attachments one session keeps (IMM-2220): those of
-- messages still queued, and any not deleted yet. A send is refused while
-- they exceed the per-session cap, since a run holds a queued
-- message's bytes in memory until it sends it, and a resume reads them all.
SELECT COALESCE(sum(octet_length(data)), 0)::bigint AS bytes
FROM session_attachments
WHERE session_id = sqlc.arg(session_id);

-- name: ListSessionAttachments :many
-- The kept attachments of one session among ids (IMM-2220): a resume sends
-- the ones its queued messages name.
SELECT id, media_type, data
FROM session_attachments
WHERE session_id = sqlc.arg(session_id)
  AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: DeleteSpentSessionAttachments :execrows
-- Deletes the attachments no queued message needs any more (IMM-2220), of one
-- session, or of all with session_id NULL: the ones a stored
-- message names and no queued one does (the agent took the message in, or
-- it will never be sent), and the ones no message names that are over an
-- hour old (fetched for a send that was refused, or whose message write
-- failed). A younger unnamed attachment may belong to a message not stored yet,
-- since the run stores a message after the request has stored its attachments.
-- A run calls it for its own session as it flushes and when it ends,
-- and the server's start for every session, so an unnamed attachment
-- goes at the first of those after it is an hour old.
DELETE FROM session_attachments i
WHERE (sqlc.narg(session_id)::uuid IS NULL OR i.session_id = sqlc.narg(session_id)::uuid)
  AND NOT EXISTS (
      SELECT 1 FROM session_messages m
      WHERE m.session_id = i.session_id
        AND m.queued
        AND m.attachments @> jsonb_build_array(jsonb_build_object('id', i.id::text)))
  AND (i.created_at < now() - interval '1 hour'
       OR EXISTS (
           SELECT 1 FROM session_messages m
           WHERE m.session_id = i.session_id
             AND m.attachments @> jsonb_build_array(jsonb_build_object('id', i.id::text))));

-- name: ListRequests :many
-- The request queue (IMM-2024): the messages still queued (the agent has not
-- taken them in; their session is live or will resume) and the ones in
-- progress (taken in, turn not completed, in a running session), with
-- their session, project and provider, oldest accepted first (sent_at,
-- then session id and n, so the order is stable; this is also the order
-- the row cap cuts by, and the partial index serves, so it does not use
-- priority). The priority is returned: the handler overlays the live state of
-- the runs on this server and ranks them per provider by it (the serving
-- order of a session is priority, then n).
-- The prompt is cut to 1000 characters here; the handler cuts it shorter.
-- The handler passes row_limit and tells the caller when it was reached.
-- The partial index session_messages_open_requests (migration 000003)
-- serves the open-request WHERE and this ORDER BY.
--
-- Visible rows: a row is listed when the caller reads requests in its
-- project (all_projects, or the project in readable_project_ids, or its
-- organization in readable_organization_ids) or when it sent the message
-- (created_by = sender) and holds Requests: ReadOwn there (the same three
-- tests over the own_* sets). The filters are in the WHERE, so rows the
-- caller may not see never use up the limit. project_id, provider_id and
-- session_id (IMM-2404) narrow when given.
SELECT m.session_id, m.n, m.created_by, left(m.prompt, 1000)::text AS prompt, m.sent_at, m.queued, m.consumed_at, m.priority,
       c.project_id, c.provider_id, c.provider_name, c.model, c.status AS session_status,
       p.slug AS project_slug, p.name AS project_name, p.organization_id, o.slug AS organization_slug
FROM session_messages m
JOIN sessions c ON c.id = m.session_id
JOIN projects p ON p.id = c.project_id
JOIN organizations o ON o.id = p.organization_id
WHERE ((m.queued AND c.status IN ('running', 'queued', 'idle', 'interrupted'))
       OR (NOT m.queued AND m.consumed_at IS NOT NULL AND m.completed_at IS NULL AND c.status IN ('running', 'queued')))
  AND (sqlc.arg(all_projects)::bool
       OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
       OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[])
       OR (m.created_by = sqlc.arg(sender)::text
           AND (sqlc.arg(own_all_projects)::bool
                OR p.organization_id = ANY (sqlc.arg(own_organization_ids)::uuid[])
                OR c.project_id = ANY (sqlc.arg(own_project_ids)::uuid[]))))
  AND (sqlc.narg(project_id)::uuid IS NULL OR c.project_id = sqlc.narg(project_id)::uuid)
  AND (sqlc.narg(provider_id)::uuid IS NULL OR c.provider_id = sqlc.narg(provider_id)::uuid)
  AND (sqlc.narg(session_id)::uuid IS NULL OR m.session_id = sqlc.narg(session_id)::uuid)
ORDER BY m.sent_at, m.session_id, m.n
LIMIT sqlc.arg(row_limit);

-- name: RedirectSession :one
-- Moves a session to another provider and/or model (IMM-2027): its next
-- launch (a resume) runs on them. Fenced on the generation the caller read,
-- so a resume that claimed the row since (or a newer launch) gets no rows,
-- and only a session that can still send something is touched. The
-- provider's name is stored beside its id, as at create.
UPDATE sessions
SET provider_id = sqlc.arg(provider_id),
    provider_name = sqlc.arg(provider_name),
    model = sqlc.arg(model),
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND generation = sqlc.arg(generation)
  AND status IN ('running', 'queued', 'idle', 'interrupted')
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: CountSessionDescendants :one
-- How many sessions are below id, to any depth (IMM-2652): the ones a
-- delete of id removes with it through parent_session_id's cascade.
WITH RECURSIVE below AS (
    SELECT c.id FROM sessions c WHERE c.parent_session_id = sqlc.arg(id)
    UNION
    SELECT c.id FROM sessions c JOIN below b ON c.parent_session_id = b.id
)
SELECT count(*) FROM below;

-- name: ListSessionDescendantIDs :many
-- The ids of the sessions below id, to any depth (IMM-3041): the ones a delete
-- of id removes with it, whose repository workspace claims must go too.
WITH RECURSIVE below AS (
    SELECT c.id FROM sessions c WHERE c.parent_session_id = sqlc.arg(id)
    UNION
    SELECT c.id FROM sessions c JOIN below b ON c.parent_session_id = b.id
)
SELECT id FROM below;

-- name: ListRunningSessionDescendantTitles :many
-- The titles of the sessions below id, to any depth, that are running or
-- queued (IMM-3101): a delete of id would remove them mid-run, so it is
-- refused while there is one. Read from the store, so a run on another
-- server counts.
WITH RECURSIVE below AS (
    SELECT c.id FROM sessions c WHERE c.parent_session_id = sqlc.arg(id)
    UNION
    SELECT c.id FROM sessions c JOIN below b ON c.parent_session_id = b.id
)
SELECT s.title FROM sessions s JOIN below b ON b.id = s.id
WHERE s.status IN ('running', 'queued')
ORDER BY s.created_at;

-- name: DeleteSession :execrows
-- Deletes a session of the project that no run owns (IMM-2449): its
-- messages, events and attachment records go with it in the same statement,
-- by the ON DELETE CASCADE of session_messages, session_events and
-- session_attachments (000001_baseline.sql), which are every table
-- that references a session but sessions itself, whose
-- parent_session_id cascades the same way (IMM-2652: a child goes with
-- its parent, to any depth). A running or queued session is in
-- flight on some server and is left alone: 0 rows, as for one that does not
-- exist or is in another project. The caller stops a run of its own first.
-- A running or queued session below it, to any depth, leaves it alone too
-- (IMM-3101): the cascade would remove that session mid-run, and checking
-- apart from the delete would let a resume slip in between.
WITH RECURSIVE below AS (
    SELECT c.id FROM sessions c WHERE c.parent_session_id = sqlc.arg(id)
    UNION
    SELECT c.id FROM sessions c JOIN below b ON c.parent_session_id = b.id
)
DELETE FROM sessions AS d
WHERE d.id = sqlc.arg(id)
  AND d.project_id = sqlc.arg(project_id)
  AND d.status NOT IN ('running', 'queued')
  AND NOT EXISTS (
    SELECT 1 FROM sessions s JOIN below b ON b.id = s.id
    WHERE s.status IN ('running', 'queued')
  );

-- name: StopDormantSession :one
-- Stops a session no run owns (IMM-2466): one left idle or interrupted
-- with no run on any server, as an idle one is once its harness has ended
-- (a redirect, or the API restarting). The caller has found no run of
-- it here and no live harness for it. Fenced on the generation the caller
-- read and on the status: a resume that claimed the row since (the next
-- generation, running) or a run elsewhere that took a message at the same
-- generation (running) gets no rows. It takes the next generation, as the
-- sweep does, so a harness the caller's listing missed writes nothing more.
-- Its queued messages are unqueued in the same statement, as a stopped run
-- unqueues them (UnqueueSessionMessages), so a stopped session
-- never keeps one queued; with no row stopped, none is.
WITH stopped AS (
    UPDATE sessions
    SET status = 'stopped',
        summary = sqlc.narg(summary),
        generation = generation + 1,
        updated_at = now()
    WHERE sessions.id = sqlc.arg(id)
      AND sessions.generation = sqlc.arg(generation)
      AND sessions.status IN ('idle', 'interrupted')
    RETURNING sessions.id, sessions.project_id, sessions.created_by, sessions.title, sessions.harness_kind, sessions.provider_id, sessions.provider_name, sessions.model, sessions.status, sessions.summary, sessions.created_at, sessions.updated_at, sessions.generation, sessions.single_reply, sessions.unattended, sessions.idempotency_key, sessions.request_hash, sessions.image_id, sessions.image_reference, sessions.parent_session_id, sessions.parent_tool_call_id, sessions.depth, sessions.subscription_id
), unqueued AS (
    UPDATE session_messages m
    SET queued = false
    FROM stopped
    WHERE m.session_id = stopped.id
      AND m.queued
)
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
FROM stopped;

-- name: ReopenStoppedSession :one
-- Reopens a session a person stopped (IMM-2552): stopped goes back to
-- idle, the state an shutdown between turns leaves, with no harness up, so the
-- next message relaunches it through the ordinary resume and the agent picks
-- up from its SDK transcript. Fenced on the status and on the generation the
-- caller read, so of two racing requests exactly one gets the row (the other
-- gets no rows and reads it again), and it takes the next generation, as every
-- claim does, so a harness the caller's check missed writes nothing more. A
-- single-reply session is never reopened: it takes no second message.
-- The summary is written by the caller, with its end reason cleared.
UPDATE sessions
SET status = 'idle',
    summary = sqlc.narg(summary),
    generation = generation + 1,
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND generation = sqlc.arg(generation)
  AND status = 'stopped'
  AND NOT single_reply
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: ListProjectSessionIDsByStatus :many
-- The project's sessions in any of statuses, oldest first, for a bulk
-- delete (IMM-2449), at most row_limit of them.
SELECT id
FROM sessions
WHERE project_id = sqlc.arg(project_id)
  AND status = ANY (sqlc.arg(statuses)::text[])
ORDER BY created_at, id
LIMIT sqlc.arg(row_limit);

-- name: CountProjectSessionsByStatus :one
-- How many of the project's sessions are in any of statuses: the
-- number a bulk delete's confirmation names (IMM-2449), with the same
-- filter as ListProjectSessionIDsByStatus.
SELECT count(*)
FROM sessions
WHERE project_id = sqlc.arg(project_id)
  AND status = ANY (sqlc.arg(statuses)::text[]);

-- name: UpsertSessionRead :one
-- Advances the viewer's read marker of a session to seq, never back
-- (GREATEST of the stored marker and the new one) and never past the
-- session's last stored event (LEAST), so a marker cannot hide events
-- that do not exist yet. Returns the marker after the write.
INSERT INTO session_reads AS cr (user_id, session_id, seq)
VALUES (
    sqlc.arg(user_id)::text, sqlc.arg(session_id)::uuid,
    LEAST(sqlc.arg(seq)::bigint,
          (SELECT COALESCE(MAX(e.seq), 0) FROM session_events e WHERE e.session_id = sqlc.arg(session_id)::uuid))
)
ON CONFLICT (user_id, session_id) DO UPDATE
    SET seq = GREATEST(cr.seq, EXCLUDED.seq),
        updated_at = CASE WHEN EXCLUDED.seq > cr.seq THEN now() ELSE cr.updated_at END
RETURNING cr.seq;

-- name: RenameSession :one
-- Sets a session's title (IMM-2610) and, when it changed, writes the
-- project's audit row in the same statement, so the two cannot part. The
-- row is locked first so the audited change is the one this write made.
-- updated_at is left alone: a rename is not activity and must not reorder
-- the lists. No row: the session is not in the project. Returns the
-- row as it is now and the title it replaced (equal for a repeat).
WITH old AS (
    SELECT c.id, c.title FROM sessions c
    WHERE c.id = sqlc.arg(id) AND c.project_id = sqlc.arg(project_id)
    FOR UPDATE
), up AS (
    UPDATE sessions c SET title = sqlc.arg(title)
    FROM old WHERE c.id = old.id
    RETURNING c.title
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(renamed_by)::text, 'conversation_title', 'set',
           'conversation ' || old.id::text || ': renamed to ' || left(up.title, 130)
    FROM up, old
    WHERE old.title <> up.title
)
SELECT up.title, old.title AS previous_title FROM up, old;

-- name: DismissSession :one
-- Moves a failed or interrupted session out of the active list (IMM-2618):
-- one row in session_dismissals stamped now, which holds until the
-- session's status next changes (updated_at moves past it). Idempotent:
-- a repeat only moves the stamp. No row for any other status or an unknown
-- id, so the caller reads the session again to tell which.
INSERT INTO session_dismissals (session_id, dismissed_at)
SELECT c.id, now()
FROM sessions c
WHERE c.id = sqlc.arg(id)
  AND c.status IN ('failed', 'interrupted')
ON CONFLICT (session_id) DO UPDATE SET dismissed_at = EXCLUDED.dismissed_at
RETURNING session_id;

-- name: ListDismissedSessionIDs :many
-- Which of ids are dismissed now (IMM-2618): a dismissal not older than the
-- session's last status change.
SELECT d.session_id
FROM session_dismissals d
JOIN sessions c ON c.id = d.session_id
WHERE d.session_id = ANY (sqlc.arg(ids)::uuid[])
  AND d.dismissed_at >= c.updated_at;

-- name: ProjectSettingsChangedAt :one
-- When what a launch reads last changed (IMM-2641): the project's secrets
-- and instructions and its network rules (the audit rows record a delete
-- too, which an updated_at cannot; a network change reaches a running
-- session's NetworkPolicy at once, IMM-2771, but it still counts, IMM-2909:
-- a restart is a fresh launch on the current rules, which is what the
-- owner is offered), its organization's instructions (only that kind of
-- organization_audit_events row: the email backend's changes are not read at
-- a launch, so a restart would apply nothing, IMM-2753), and the session's image
-- (its resources). A running harness keeps what it launched with, so a
-- change after the launch is what the Restart hint is for. NULL when none
-- was ever recorded; a NULL part is ignored.
SELECT GREATEST(
    (SELECT max(e.at) FROM project_audit_events e
      WHERE e.project_id = sqlc.arg(project_id) AND e.kind IN ('secret', 'instructions', 'egress')),
    (SELECT max(o.at) FROM organization_audit_events o
      WHERE o.organization_id = sqlc.arg(organization_id) AND o.kind = 'instructions'),
    (SELECT i.updated_at FROM harness_images i WHERE i.id = sqlc.narg(image_id))
)::timestamptz AS changed_at;

-- name: ChangeSessionModel :one
-- Changes a session's provider and model for its next launch (IMM-2716) and
-- writes the project's audit row (kind session_model) in the same statement,
-- so the two cannot part. Fenced on the generation the caller read and on
-- the choice it read (a redirect moves the choice without moving the
-- generation), and only a session with no harness (idle, interrupted or
-- stopped) is touched: no row means it moved since, and the caller reads it
-- again to say how. updated_at is left alone: a model change is not
-- activity and does not reorder the lists. The audit subject is
-- `session <id>: <old> to <new>`, both as provider/model.
-- subscription_id (IMM-2968) is set only by the switch of a session on a
-- provider onto its owner's Claude subscription (provider_id is then NULL):
-- NULL for a change between providers. Only a session with no subscription
-- is touched, so a session on one never changes here.
WITH up AS (
    UPDATE sessions AS s
    SET provider_id = sqlc.arg(provider_id),
        provider_name = sqlc.arg(provider_name),
        model = sqlc.arg(model),
        subscription_id = sqlc.narg(subscription_id)
    WHERE s.id = sqlc.arg(id)
      AND s.subscription_id IS NULL
      AND s.generation = sqlc.arg(generation)
      AND s.status IN ('idle', 'interrupted', 'stopped')
      AND s.provider_id IS NOT DISTINCT FROM sqlc.narg(old_provider_id)::uuid
      AND s.model = sqlc.arg(old_model)
    RETURNING s.id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, up.project_id, sqlc.arg(changed_by)::text, 'session_model', 'set',
           left('session ' || up.id::text || ': ' || sqlc.arg(old_label)::text || ' to ' || up.provider_name || '/' || up.model, 200)
    FROM up
)
SELECT up.id, up.project_id, up.created_by, up.title, up.harness_kind, up.provider_id, up.provider_name, up.model, up.status, up.summary, up.created_at, up.updated_at, up.generation, up.single_reply, up.unattended, up.idempotency_key, up.request_hash, up.image_id, up.image_reference, up.parent_session_id, up.parent_tool_call_id, up.depth, up.subscription_id FROM up;

-- name: ChangeSessionImage :one
-- Changes the image a session launches with (IMM-2780) and writes the
-- project's audit row (kind session_image) in the same statement, so the two
-- cannot part. Fenced as ChangeSessionModel is: on the generation the caller
-- read and on the image it read, and only a session with no harness (idle,
-- interrupted or stopped) is touched; no row means it moved since. The image
-- id and its reference are written together, since every launch runs the
-- stored reference (the stock image's is replaced by the deploy's at launch).
-- updated_at is left alone. The audit subject is
-- `session <id>: <old image> to <new image>`.
WITH up AS (
    UPDATE sessions AS s
    SET image_id = sqlc.arg(image_id),
        image_reference = sqlc.arg(image_reference)
    WHERE s.id = sqlc.arg(id)
      AND s.generation = sqlc.arg(generation)
      AND s.status IN ('idle', 'interrupted', 'stopped')
      AND s.image_id IS NOT DISTINCT FROM sqlc.narg(old_image_id)::uuid
      AND s.image_reference = sqlc.arg(old_image_reference)
    RETURNING s.id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, up.project_id, sqlc.arg(changed_by)::text, 'session_image', 'set',
           left('session ' || up.id::text || ': ' || sqlc.arg(old_label)::text || ' to ' || sqlc.arg(new_label)::text, 200)
    FROM up
)
SELECT up.id, up.project_id, up.created_by, up.title, up.harness_kind, up.provider_id, up.provider_name, up.model, up.status, up.summary, up.created_at, up.updated_at, up.generation, up.single_reply, up.unattended, up.idempotency_key, up.request_hash, up.image_id, up.image_reference, up.parent_session_id, up.parent_tool_call_id, up.depth, up.subscription_id FROM up;

-- name: SetSessionBranch :execrows
-- The branch a session's harness reports (IMM-2952), fenced like
-- AppendSessionEvents: 0 rows when the run has been superseded or the session
-- deleted. An empty branch is stored as it is: the harness has none now.
WITH fence AS (
    SELECT c.id
    FROM sessions c
    WHERE c.id = sqlc.arg(session_id)
      AND c.generation = sqlc.arg(generation)
)
INSERT INTO session_branches (session_id, branch, updated_at)
SELECT fence.id, sqlc.arg(branch)::text, now() FROM fence
ON CONFLICT (session_id) DO UPDATE SET branch = EXCLUDED.branch, updated_at = EXCLUDED.updated_at;

-- name: ListSessionBranches :many
-- The branch of each of ids that has reported a non-empty one (IMM-2952):
-- one read for a page, so a listing costs one query more, only when it has
-- rows. Scoping is the caller's: it passes the ids of rows it was already
-- allowed to read.
SELECT session_id, branch
FROM session_branches
WHERE session_id = ANY (sqlc.arg(ids)::uuid[])
  AND branch <> '';

-- name: MarkSessionReposReleased :exec
-- Records that the retention sweep released session id's repository workspace
-- (IMM-3136). A session that is gone, or running or queued (a resume claimed it
-- since the sweep read it), records nothing.
INSERT INTO session_repos_released (session_id)
SELECT s.id FROM sessions s
WHERE s.id = sqlc.arg(id) AND s.status NOT IN ('running', 'queued')
ON CONFLICT (session_id) DO UPDATE SET released_at = now();

-- name: ClearSessionReposReleased :exec
-- A launch mounted a repository workspace for session id (IMM-3136): it is not
-- released any more.
DELETE FROM session_repos_released WHERE session_id = sqlc.arg(id);

-- name: GetSessionReposReleased :one
-- When session id's repository workspace was released (IMM-3136); no rows when
-- it has not been.
SELECT released_at FROM session_repos_released WHERE session_id = sqlc.arg(id);

-- name: ListExpiredChildSessions :many
-- The sub-agent sessions the child sweep deletes (IMM-3115): sessions with a
-- parent that are stopped or failed, and have been since before retention
-- (session_ends, which triggers on sessions keep), oldest end first, at most
-- row_limit, after the page key (after_ended_at, after_id): pass -infinity and
-- the zero uuid for the first page, then the last row's. A pass pages past
-- children it could not delete, so a run of held or refused ones never hides
-- the expired children behind them. Top-level sessions have no session_ends
-- row and are never listed; nor is a child whose result was not delivered
-- (session_undelivered_results). The status is checked here too, so a row a
-- resume is clearing in the same moment is not taken.
SELECT s.id, e.ended_at
FROM sessions s
JOIN session_ends e ON e.session_id = s.id
WHERE s.parent_session_id IS NOT NULL
  AND s.status IN ('stopped', 'failed')
  AND e.ended_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8)
  AND (e.ended_at, e.session_id) > (sqlc.arg(after_ended_at)::timestamptz, sqlc.arg(after_id)::uuid)
  AND NOT EXISTS (SELECT 1 FROM session_undelivered_results u WHERE u.session_id = s.id)
ORDER BY e.ended_at, e.session_id
LIMIT sqlc.arg(row_limit);

-- name: MarkSessionResultUndelivered :exec
-- Records that the sub-agent session id's result was not delivered to its
-- parent (IMM-3115), so the child sweep keeps it. A session already deleted
-- records nothing.
INSERT INTO session_undelivered_results (session_id)
SELECT s.id FROM sessions s WHERE s.id = sqlc.arg(id)
ON CONFLICT (session_id) DO NOTHING;

-- name: CountUnendedSessionDescendants :one
-- How many sessions below id, to any depth, are not ended (IMM-3115): not
-- stopped or failed. The child sweep leaves a session with one alone, since
-- deleting it would delete them by the cascade, an idle one waiting for a
-- message among them.
WITH RECURSIVE below AS (
    SELECT c.id FROM sessions c WHERE c.parent_session_id = sqlc.arg(id)
    UNION
    SELECT c.id FROM sessions c JOIN below b ON c.parent_session_id = b.id
)
SELECT count(*) FROM sessions s JOIN below b ON b.id = s.id
WHERE s.status NOT IN ('stopped', 'failed');

-- name: ListSessionChildEnds :many
-- When each ended direct child of id ended (IMM-3115), for the session read's
-- dispatched_children: a child that is not ended has no row.
SELECT e.session_id, e.ended_at
FROM session_ends e
JOIN sessions s ON s.id = e.session_id
WHERE s.parent_session_id = sqlc.arg(id);
