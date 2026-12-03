// The process umask for everything the harness and the agent create in the
// project's files (IMM-2463). The folder is root:10001 mode 2775 (setgid) on
// the NFS export, and the owner reaches it over SMB and SSH as a member of
// the huddle-files group (gid 10001). With the default umask 022 the agent's
// files are 0644 and its folders 0755, so the owner could read but not edit
// them. 002 keeps the group write bit: files 0664, folders 2775 (a new
// folder inherits setgid from its parent).

/** The group-writable umask. */
export const FILES_UMASK = 0o002;

/**
 * Set the process umask. A child process inherits it, so the SDK subprocess
 * and the agent's Bash tool create files with it too. The harness image has
 * no shell wrapper to do this (the entrypoint is `node`), so the process
 * sets its own. Returns the previous umask.
 */
export function applyFilesUmask(): number {
  return process.umask(FILES_UMASK);
}
