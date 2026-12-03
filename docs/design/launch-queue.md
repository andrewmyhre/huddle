# The launch queue (IMM-2438 design)

Status: built in the same PR. Base: origin/main b3f3aed2. Related: IMM-2413 (a slot wait reads `queued`), IMM-2209 (queued messages resume after a restart), IMM-2654 and IMM-2653 (a parent yields its slot while a dispatched child runs), IMM-2657 (absorbs IMM-2485; its "retry a refused launch" line is covered by this one).

Owner intent (IMM-2438 comment, 2026-11-19): a client sends thousands of sessions at once and only tracks them. huddle works them off on a single-GPU provider at `concurrency_limit` 1. A queued session holds no harness pod, the pod launches when it reaches the front of its provider's line, it reads `queued` until then, the line survives an API restart, and the wait has no short timer.

## 1. The problem on main

`drive` launched the pod first. The provider slot was taken in `pump`, after the harness said Hello, so every accepted session held a pod while it waited for the provider, and the namespace's pod quota refused the eleventh. The refused launch failed the session with no retry.

## 2. Design

### 2.1 A launch ticket before the pod

`drive` asks for the provider's slot before `launcher.Launch` (`launchInLine`, `server/sessionlaunch.go`) and holds it through the launch. The slot then belongs to the first turn: `pump` finds it granted and sends the prompt. There is one line per provider, the existing `providerSlots`, so the limit, `setLimit`, "process next" (`promote`) and the Queue's line numbers keep working with no new counter.

- **Tickets.** `acquireLaunch` joins the line as a ticket keyed by when the session's oldest unsent message was accepted (`sent_at`). Tickets are ordered by that key wherever they join, so a run rebuilt late after a restart takes its old place.
- **Tiers.** A ticket is behind every waiter that already holds a pod (a parent taking its slot back after a dispatch, a follow-up turn), because a slot unblocks those at once and otherwise they would hold their pods for as long as the backlog. Waiters with no ticket keep their first-come order. The priority is bounded: after `ticketEvery` (4) grants to such waiters in a row while a ticket waits, the next grant goes to the oldest ticket, so a steady stream of follow-up turns delays the line by at most four turns per launch and cannot starve it. A count was chosen over a clock ("the oldest ticket goes first after two minutes") because it behaves the same under any load, needs no time source in the line and is exactly testable; the cost is that with a very slow turn the wait is four slow turns, which is the same as one launch's worth of delay at the front of the line. A dispatched child asks without a ticket: its parent holds a pod and waits on it, so it is served ahead of the tickets. `promote` clears the ticket, so a moved ticket stays ahead of later joiners.
- **No timer.** The wait selects only on the slot, the run's stop, a redirect, the run's context and a newer launch taking over. Nothing times it out.
- **Status.** While it waits the run stores `queued` once (`slotWaiting`) and `running` when granted (`slotGranted`), as IMM-2413 does for a turn; a slot granted at once stores nothing.

### 2.2 Quota refusal is a wait

The kube driver marks the API's "exceeded quota" refusal (`runtime.ErrQuotaExceeded`, `runtime.IsQuotaRefused`; the message is unchanged). The namespace's quota is one state shared by every run, so it is one gate (`quotaGate`, `server/sessionlaunch.go`) and not a poll per ticket:

- The first launch the quota refuses closes the gate, gives its slot back and waits at it. Every other run that is granted a slot sees the gate closed and goes to wait at it too, asking the cluster nothing. A run at the gate holds no slot and keeps its place: the gate registers waiters by their ticket key.
- The gate opens when a pod of this server ends (a run that had a session finishing) and, as a backstop for pods that end elsewhere, after a doubling backoff (1s up to 30s, reset by a launch that succeeds). Opening wakes the waiters one at a time, oldest key first, each joining its provider's line before the next is woken, so the oldest ticket is granted the room that freed.
- The status is stored once: `queued` when the run first has to wait (for the slot or for quota), `running` when the launch has succeeded. A refusal and the retry write and notify nothing more, so a refused session does not flap between `running` and `queued`.
- One `launch_waiting` notice is stored when a run first waits for quota and is stored again every `quotaNoticeEvery` (10 minutes) while it still waits, so the reason is on screen however long the wait.
- A refusal where the pod asks for more than the quota holds at all (`runtime.QuotaUnsatisfiable`: `requested` above `limited` for a resource, parsed from the API's message) can never be met by waiting, so it fails the session at once with the reason, as any launch error does (the `launch_failed` notice names it). A message that does not parse is read as a wait.
- It also serves a dispatched child (IMM-2657's "a quota refusal retries"), but with a bound (`childQuotaWait`, 5 minutes): the owner said no short timeout for sessions, whose client only tracks them, but a child's parent is blocked on the result and holds a pod, so past the bound the refusal becomes the child's error and the parent carries on. This is the child launch retry of IMM-2657; the rest of IMM-2657 (the image per sub-agent) is not done here.
- The call to the launcher is bounded (`launchBound`, 5 minutes), since a hung call to the cluster would hold the provider's slot, and a stop or delete while it runs cancels it: the session then ends `stopped`, not failed with "context canceled".

The gate is the backstop for pods the line does not count: idle sessions keep their pods, as do parents waiting on children.

### 2.3 Restart: the line is rebuilt from the database

Nothing new is stored. A waiting session already has its first message stored `queued` (`sent_at` is the accept time) and status `queued`.

- **Sweep.** `MarkRunningSessionsInterrupted` makes a running or queued session `interrupted` (resumable) as before. A single-reply session used to fail; now one that is `queued` with an unsent message is interrupted too, because queued means no pod yet and it sent nothing. A child still fails (its parent's run is gone).
- **List.** `ListSessionsWithQueuedMessages` includes a single-reply session only when interrupted (nothing else leaves one interrupted) and orders by the oldest queued message's `sent_at`, then id, which is the line's order.
- **Resume.** `resumeQueued` runs each one through the ordinary resume, which relaunches through `launchInLine`, the unsent messages first. Ticket keys come from the stored `sent_at`, so the in-memory line comes out in the stored order whatever order the resumes finish in, and a session accepted after the restart sorts behind every restored one.
- **Resume slots.** An automatic resume holds one of four resume slots until its harness says Hello. A run that has to wait in the line now releases it at once (`lineC`), so thousands of waiting runs are rebuilt without launching anything, and the four slots only throttle pods that are actually being created.
- **Transient `interrupted` for single-reply sessions.** A single-reply session that was waiting reads `interrupted` from the sweep until its resume relaunches it (and `queued` again, or `running`, as the line rebuilds): seconds to a minute for a large line, since the resumes are made one by one. It was not left `queued` through the sweep because a `queued` row with no run on this server reads as another server's everywhere (the resume claim only takes `idle` or `interrupted`; stop, delete and the 409 rules treat it as running elsewhere), and changing those rules for one state is a larger change than the wait it saves. A client that tracks single-reply sessions must not treat `interrupted` as final during a deploy; it is not final, and the session is not re-sent.
- **A graceful stop.** A run waiting to launch when the server stops ends `interrupted` with its message still queued (it never launched), so the same path restores it.

### 2.4 Parents, children and limit 1

- A parent that dispatches yields its slot (IMM-2654). The dispatch creates the child after the yield, so the slot the parent gives back goes to the first ticket in line; the child asks without a ticket and is served next, ahead of every other ticket, and the parent's re-acquire is served ahead of the tickets too. So at limit 1 the parent holds no slot while it waits, the child launches and completes, and the parent continues; each dispatch lets up to two waiting sessions through first (one at the yield, one when the child's turn completes and its slot goes back before the parent's re-acquire is in line). Creating the child before the yield would remove the first of those; it is a change to the dispatch handler (IMM-2655's area) and is left as a follow-up. A waiting parent keeps its pod, so the quota backstop in 2.2 is what stops pods held by parents from starving a launch: a launch that finds no quota gives its slot back instead of holding it, so a parent can always re-acquire.
- Not solved here: every pod of the quota held by a parent that waits on a child that cannot get a pod. The dispatch fan-out and depth caps (IMM-2653) are what keep quota free for children; this change only makes the wait unbounded and non-failing.

### 2.5 What is shown

- The session reads `queued` in Activity while it waits, with no pod. The request's line number (`GET /api/v1/requests`, `position`) comes from the run's slot (`slotWait`), now set for the launch ticket, so a waiting session is numbered in the provider's line like any waiting turn. After a restart, before a run is rebuilt, the stored view is used as for any resumable session.
- `can_redirect` is true for a session waiting to launch (`launchWaiting`): nothing runs yet, so moving it to another provider costs nothing. Stop and delete of a waiting session leave the line and end it without a pod to stop.
- A quota wait adds the `launch_waiting` notice once.

## 3. Costs and limits

- **Memory.** Each accepted session is a `sessionRun` with two goroutines until it launches. Measured: about 17 KB of heap per waiting run locally and 26 KB in CI (`TestWaitingSessionsHoldNoPodAndLittleMemory`; 3000 waiting runs, now 1000 so the runner stops inside its test bound), so 5000 waiting sessions is about 85 to 130 MB of API heap. Queued attachment bytes are held in memory too, bounded by the existing 64 MiB per session.
- **Throughput.** The slot is held while the pod is created, so with a slow pod start the provider idles for that time between turns. Launching the next pod while the last turn finishes (a look-ahead of one) is the obvious improvement and is not built: it needs a second claim on the line, and the owner's done-when does not ask for it.
- **One API process.** The line is in memory per process, as `providerSlots` always was.

## 4. A project delete (IMM-2446)

A session can wait to launch for hours with no pod, so a delete of its project can find it in the provider's line or at the quota gate. `StopProject` sets a per-project "deleting" mark on the runner before it stops anything, and `Delete` ends it (`EndProjectDelete`) when the delete ends. A delete that failed lifts the mark, so the project launches again. A delete that finished keeps refusing: a project id is a uuid and is never reused, so a launch whose plan was built before the delete and registers after it must still be refused. The runner remembers the last 1024 finished deletes (a bounded FIFO, about 40 KB) rather than reading the project row under its lock; a launch can only trail its delete by seconds. While the mark is set:

- `launchSession` refuses a launch in the project with `errProjectDeleting` (409 on create and resume; a dispatched child's launch fails with it). The check is in the step that registers the run, under the runner's lock, so one pass of `StopProject` over the registered runs cannot miss a launch.
- A run waiting in the line or at the gate is registered, so the same pass stops it; and a run whose slot is granted before the stop reaches it checks the mark after the grant, gives the slot back and ends without launching (`launchInLine`).
- A queued message resumed automatically (`resumeQueued`) during a delete is retried, not given up, because the delete may yet fail. If it finishes, the session's row is gone and the retry settles.

The mark is per process, as the line is (section 3): with more than one api pod, a launch on pod B is not refused by pod A's mark, and `StopProject` reaches only the runs on its own pod. No cross-pod guard is built. A crash in the middle of a delete loses the mark, and leaves whatever steps had finished (runs stopped, claims or folder removed) with the project row still stored; retrying the delete converges because every step is idempotent and the row is removed last.
