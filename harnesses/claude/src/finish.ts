// The harness has several ways out (a signal, the SDK session ending, the
// hub giving up) and all of them must run the same shutdown exactly once:
// stop the SDK, finish every agent, flush the hub stream. Every caller must
// also wait for that shutdown to complete before it exits the process.
//
// The second half is the trap. On SIGTERM, stopping the runner ends the SDK
// session, which wakes the session-ended path too; if that path returned as
// soon as it saw a shutdown had started, it would call process.exit while
// the AgentFinished events were still queued, and the hub would never see
// them (found by the harness/e2e test, IMM-2092).

/**
 * Wrap a shutdown routine so the first call runs it with its exit code and
 * every call, first or later, resolves with that first code only once the
 * routine has finished.
 */
export function once(shutdown: () => Promise<void>): (code: number) => Promise<number> {
  let finishing: Promise<number> | undefined;
  return (code: number) => {
    if (!finishing) finishing = shutdown().then(() => code);
    return finishing;
  };
}
