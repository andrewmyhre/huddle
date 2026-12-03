// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Writes the ts-<name>.bin wire fixtures under harness/hub/testdata/wire
// that Go's TestWireFromTypeScript (harness/hub/wire_test.go) reads back,
// and fails if any TypeScript encoding differs from the Go <name>.bin bytes.
//
// Run from anywhere (paths are resolved from this file), after pnpm install
// in harnesses/claude:
//
//   node --experimental-strip-types harnesses/claude/scripts/write-wire.ts
//
// The fixture builder lives in src/wireFixtures.ts; this script imports the
// compiled dist/wireFixtures.js and runs `pnpm build` first if dist/ is
// missing. The file itself is plain ESM JavaScript (no TypeScript syntax),
// so it also runs on Node builds without type stripping once dist/ exists.

import { spawnSync } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const pkgRoot = join(here, '..');

function fail(message) {
  console.error(`write-wire: ${message}`);
  process.exit(1);
}

const distEntry = join(pkgRoot, 'dist', 'wireFixtures.js');
if (!existsSync(distEntry)) {
  spawnSync('pnpm', ['build'], { cwd: pkgRoot, stdio: 'inherit' });
  if (!existsSync(distEntry)) {
    fail(
      `cannot find dist/wireFixtures.js and pnpm build failed; run 'pnpm install && pnpm build' in ${pkgRoot}`,
    );
  }
}

const { wireDir, wireFixtures } = await import(distEntry);

const hex = (bytes) => Buffer.from(bytes).toString('hex');
let failures = 0;
let wrote = 0;

for (const [name, fixture] of Object.entries(wireFixtures)) {
  const goPath = join(wireDir, `${name}.bin`);
  if (!existsSync(goPath)) {
    fail(
      `missing Go fixture ${goPath}; run 'go test ./harness/hub -run TestWireFixtures -update' from the repo root first`,
    );
  }
  const goBytes = readFileSync(goPath);
  const tsBytes = fixture.encode(fixture.message);
  if (hex(goBytes) !== hex(tsBytes)) {
    console.error(`write-wire: ${name}: TypeScript encoding differs from the Go fixture`);
    console.error(`  go: ${hex(goBytes)}`);
    console.error(`  ts: ${hex(tsBytes)}`);
    failures += 1;
    continue;
  }
  mkdirSync(wireDir, { recursive: true });
  writeFileSync(join(wireDir, `ts-${name}.bin`), tsBytes);
  wrote += 1;
}

if (failures > 0) {
  fail(`${failures} fixture(s) do not match the Go encoding; ${wrote} written`);
}
console.log(`write-wire: wrote ${wrote} ts-*.bin fixtures to ${wireDir}`);
