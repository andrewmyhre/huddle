#!/usr/bin/env node
// A fake of the Claude CLI's auth commands for the login relay's tests
// (IMM-2961). It prints the real CLI's captured output (auth-login-*.out and
// auth-status-fake.json, captured from 2.1.322 under an empty env and a dead
// proxy) and reads the pasted code from stdin by line, as the real one does.
//
// FAKE_RECORD: a file each run appends one JSON line to: argv, env names, and
//   every stdin line it read.
// FAKE_GOOD_CODE: the code that signs in; any other prints the failure line.
// FAKE_ECHO_CODE=1: the failure line quotes the code, so a test can prove the
//   relay scrubs it.
// FAKE_NO_URL=1: print no URL and wait.
// FAKE_LOGOUT_EXIT: the exit status of auth logout (default 0).
import { appendFileSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const args = process.argv.slice(2);
const record = (extra) => {
  if (!process.env.FAKE_RECORD) return;
  appendFileSync(process.env.FAKE_RECORD, JSON.stringify({ args, env: Object.keys(process.env).sort(), ...extra }) + '\n');
};

if (args[0] === 'auth' && args[1] === 'status') {
  record({});
  const s = JSON.parse(readFileSync(join(here, 'auth-status-fake.json'), 'utf8'));
  s.email = 'owner@example.com';
  s.orgName = 'Owner Org';
  process.stdout.write(JSON.stringify(s, null, 2) + '\n');
  process.exit(0);
}
if (args[0] === 'auth' && args[1] === 'logout') {
  record({});
  process.stdout.write('Successfully logged out from your Anthropic account.\n');
  process.exit(Number(process.env.FAKE_LOGOUT_EXIT ?? 0));
}
if (args.join(' ') !== 'auth login --claudeai') {
  record({});
  process.stderr.write(`fake-claude: unexpected args ${args.join(' ')}\n`);
  process.exit(2);
}
if (!process.env.FAKE_NO_URL) {
  // The captured output up to and including the prompt, which has no newline.
  const out = readFileSync(join(here, 'auth-login-claudeai.out'), 'utf8');
  // Two writes, split inside the URL, as a pipe may deliver it.
  const cut = out.indexOf('oauth/authorize') + 5;
  process.stdout.write(out.slice(0, cut));
  setTimeout(() => process.stdout.write(out.slice(cut)), 20);
}
const lines = [];
const rl = createInterface({ input: process.stdin });
rl.on('line', (line) => {
  lines.push(line);
  record({ stdin: lines });
  if (line === process.env.FAKE_GOOD_CODE) {
    process.stdout.write('\nLogin successful.\n');
    process.exit(0);
  }
  const why = process.env.FAKE_ECHO_CODE ? `Invalid code ${line}` : 'Request failed with status code 400';
  process.stdout.write(`\nLogin failed: ${why}\n`);
  process.exit(1);
});
// Like the real CLI, stdin closing does not end it.
setInterval(() => undefined, 1000);
