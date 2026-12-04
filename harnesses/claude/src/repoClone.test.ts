import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync, symlinkSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { cloneRepos, parseRepoClones, scrubReason, sendRepoCloneReport, repoGit, type RepoGit } from './repoClone.js';

const TOKEN = 'ghs_SECRETtoken0123456789abcdef';

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', '-c', 'commit.gpgsign=false', ...args], { cwd, encoding: 'utf8' }).trim();
}

let root: string;
let remote: string; // stands in for https://github.com
let repos: string; // stands in for /repos
beforeEach(() => {
  root = realpathSync(mkdtempSync(join(tmpdir(), 'rc-')));
  remote = join(root, 'remote');
  repos = join(root, 'repos');
  mkdirSync(repos);
  const seed = join(root, 'seed');
  mkdirSync(join(remote, 'acme'), { recursive: true });
  mkdirSync(seed);
  git(seed, 'init', '-q', '-b', 'main');
  writeFileSync(join(seed, 'a.txt'), 'one\n');
  git(seed, 'add', '.');
  git(seed, 'commit', '-q', '-m', 'first');
  git(root, 'clone', '-q', '--bare', seed, join(remote, 'acme', 'api.git'));
  git(root, 'clone', '-q', '--bare', seed, join(remote, 'acme', 'web.git'));
});
afterEach(() => {
  rmSync(root, { recursive: true, force: true });
});

const clone = (name: string) => ({ repository: `acme/${name}`, path: join(repos, name) });
const run = (names: string[], extra = {}) => cloneRepos(names.map(clone), { base: remote, ...extra });

describe('parseRepoClones', () => {
  it('reads the server list and names what it ignores', () => {
    const raw = JSON.stringify([
      { repository: 'acme/api', path: '/repos/api' },
      { repository: 'acme/web', path: '/repos/../etc' },
      { repository: 'acme/x', path: '/repos/a/b' },
      { repository: 'bad name', path: '/repos/c' },
      { repository: 'acme/api', path: '/repos/api' },
      { repository: 'acme/api', path: '/elsewhere/api' },
    ]);
    const got = parseRepoClones(raw);
    expect(got.clones).toEqual([{ repository: 'acme/api', path: '/repos/api' }]);
    expect(got.ignored.length).toBe(5);
    expect(parseRepoClones(undefined)).toEqual({ clones: [], ignored: [] });
    expect(parseRepoClones('nope').ignored).toEqual(['(the whole value)']);
  });
});

describe('cloneRepos', () => {
  it('clones into a missing and into an empty folder', async () => {
    mkdirSync(join(repos, 'web'));
    const got = await run(['api', 'web']);
    expect(got.map((r) => [r.repository, r.status, r.reason])).toEqual([
      ['acme/api', 'cloned', ''],
      ['acme/web', 'cloned', ''],
    ]);
    expect(readFileSync(join(repos, 'api', 'a.txt'), 'utf8')).toBe('one\n');
    expect(git(join(repos, 'web'), 'rev-parse', '--abbrev-ref', 'HEAD')).toBe('main');
  });

  it('fetches an existing clone and leaves the working tree, index and branch alone', async () => {
    await run(['api']);
    const dir = join(repos, 'api');
    git(dir, 'checkout', '-q', '-b', 'work');
    writeFileSync(join(dir, 'a.txt'), 'edited\n');
    writeFileSync(join(dir, 'new.txt'), 'untracked\n');
    git(dir, 'add', 'a.txt');
    // The remote moves on.
    const other = join(root, 'other');
    git(root, 'clone', '-q', join(remote, 'acme', 'api.git'), other);
    writeFileSync(join(other, 'b.txt'), 'two\n');
    git(other, 'add', '.');
    git(other, 'commit', '-q', '-m', 'second');
    git(other, 'push', '-q', 'origin', 'main');
    const head = git(dir, 'rev-parse', 'HEAD');
    const status = git(dir, 'status', '--porcelain');

    const got = await run(['api']);
    expect(got[0].status).toBe('updated');
    expect(git(dir, 'rev-parse', 'HEAD')).toBe(head);
    expect(git(dir, 'rev-parse', '--abbrev-ref', 'HEAD')).toBe('work');
    expect(git(dir, 'status', '--porcelain')).toBe(status);
    expect(readFileSync(join(dir, 'a.txt'), 'utf8')).toBe('edited\n');
    expect(existsSync(join(dir, 'b.txt'))).toBe(false);
    // It did fetch: the remote-tracking branch moved.
    expect(git(dir, 'rev-parse', 'origin/main')).not.toBe(head);
  });

  it('fails a folder that holds something else and overwrites nothing', async () => {
    mkdirSync(join(repos, 'api'));
    writeFileSync(join(repos, 'api', 'mine.txt'), 'keep\n');
    // A clone of a different repository.
    git(root, 'clone', '-q', join(remote, 'acme', 'web.git'), join(repos, 'web'));
    // A file, and a symlink.
    writeFileSync(join(repos, 'file'), 'x');
    symlinkSync(root, join(repos, 'link'));
    const got = await cloneRepos([clone('api'), { repository: 'acme/api', path: join(repos, 'web') }, clone('file'), clone('link')], { base: remote });
    expect(got.map((r) => r.status)).toEqual(['failed', 'failed', 'failed', 'failed']);
    expect(got[0].reason).toContain('left alone');
    expect(readFileSync(join(repos, 'api', 'mine.txt'), 'utf8')).toBe('keep\n');
    expect(existsSync(join(repos, 'api', '.git'))).toBe(false);
    expect(git(join(repos, 'web'), 'config', '--get', 'remote.origin.url')).toBe(join(remote, 'acme', 'web.git'));
    expect(readFileSync(join(repos, 'file'), 'utf8')).toBe('x');
  });

  it('a failure does not stop the rest, and says why', async () => {
    const got = await cloneRepos([{ repository: 'acme/missing', path: join(repos, 'missing') }, clone('api')], { base: remote });
    expect(got.map((r) => r.status)).toEqual(['failed', 'cloned']);
    expect(got[0].reason).not.toBe('');
    expect(await cloneRepos([{ repository: 'acme/api', path: join(root, 'nowhere', 'api') }], { base: remote })).toMatchObject([{ status: 'failed' }]);
  });

  it('never writes the token to .git/config, the remote url, the reports or the log', async () => {
    const env = { GIT_CONFIG_COUNT: '1', GIT_CONFIG_KEY_0: 'http.https://github.com/.extraheader', GIT_CONFIG_VALUE_0: `Authorization: basic ${Buffer.from('x-access-token:' + TOKEN).toString('base64')}`, GH_TOKEN: TOKEN };
    Object.assign(process.env, env);
    const log: string[] = [];
    try {
      const got = await cloneRepos([clone('api'), { repository: 'acme/missing', path: join(repos, 'missing') }], { base: remote, log: (l) => log.push(l) });
      await run(['api']); // and a fetch
      const cfg = readFileSync(join(repos, 'api', '.git', 'config'), 'utf8');
      const all = [cfg, git(join(repos, 'api'), 'remote', '-v'), JSON.stringify(got), log.join('\n')].join('\n');
      for (const secret of [TOKEN, env.GIT_CONFIG_VALUE_0, 'extraheader', Buffer.from('x-access-token:' + TOKEN).toString('base64')]) expect(all).not.toContain(secret);
    } finally {
      for (const k of Object.keys(env)) delete process.env[k];
    }
  });

  it('turns git off credential helpers, even one the host configures', async () => {
    const cfg = join(root, 'gitconfig');
    writeFileSync(cfg, '[credential]\n\thelper = store\n');
    process.env.GIT_CONFIG_GLOBAL = cfg;
    try {
      expect(git(root, 'config', '--get', 'credential.helper')).toBe('store');
      const r = await repoGit(root, ['config', '--get', 'credential.helper']);
      expect(r.stdout.trim()).toBe('');
    } finally {
      delete process.env.GIT_CONFIG_GLOBAL;
    }
  });

  it('turns a git that throws into a failed report and goes on', async () => {
    let calls = 0;
    const git: RepoGit = async (cwd, args) => {
      if (++calls === 1) throw new Error('boom https://u:hunter2@github.com/x');
      return repoGit(cwd, args);
    };
    const got = await cloneRepos([clone('api'), clone('web')], { base: remote, git });
    expect(got.map((r) => r.status)).toEqual(['failed', 'cloned']);
    expect(got[0].reason).toContain('boom');
    expect(got[0].reason).not.toContain('hunter2');
  });
});

describe('clone budget and progress (IMM-3043)', () => {
  it('skips the repositories not started when the budget has run out and goes on', async () => {
    let t = 0;
    const slow: RepoGit = async (cwd, args) => {
      t += 200_000; // each git call takes 200s of the fake clock
      return repoGit(cwd, args);
    };
    const log: string[] = [];
    const got = await run(['api', 'web'], { git: slow, now: () => t, budgetMs: 100_000, log: (l: string) => log.push(l) });
    expect(got.map((r) => [r.repository, r.status, r.reason])).toEqual([
      ['acme/api', 'cloned', ''],
      ['acme/web', 'failed', 'skipped, the clone budget ran out'],
    ]);
    expect(existsSync(join(repos, 'web'))).toBe(false);
    expect(log.join('\n')).toContain('acme/web: failed');
  });

  it('with budget left, every repository is cloned', async () => {
    const got = await run(['api', 'web'], { budgetMs: 60_000 });
    expect(got.map((r) => r.status)).toEqual(['cloned', 'cloned']);
  });

  it('reports cloning as each repository starts, then its final status, and skipped ones only final', async () => {
    let t = 0;
    const seen: string[] = [];
    const slow: RepoGit = async (cwd, args) => {
      t += 200_000;
      return repoGit(cwd, args);
    };
    await run(['api', 'web'], { git: slow, now: () => t, budgetMs: 100_000, onReport: (r: { repository: string; status: string }) => void seen.push(`${r.repository} ${r.status}`) });
    expect(seen).toEqual(['acme/api cloning', 'acme/api cloned', 'acme/web failed']);
  });

  it('sends cloning before the clone runs, not after', async () => {
    const order: string[] = [];
    const g: RepoGit = async (cwd, args) => {
      order.push('git ' + args[0]);
      return repoGit(cwd, args);
    };
    await run(['api'], { git: g, onReport: (r: { status: string }) => void order.push('report ' + r.status) });
    expect(order).toEqual(['report cloning', 'git clone', 'report cloned']);
  });

  it('a progress callback that throws does not stop the clone', async () => {
    const got = await run(['api'], {
      onReport: () => {
        throw new Error('stream gone');
      },
    });
    expect(got[0].status).toBe('cloned');
  });
});

describe('an interrupted clone is retried (IMM-3044)', () => {
  const partial = (name: string) => join(repos, `.${name}.partial`);

  it('removes the partial folder a killed clone left and clones again, saying so', async () => {
    mkdirSync(join(partial('api'), 'objects'), { recursive: true });
    writeFileSync(join(partial('api'), 'objects', 'half.pack'), 'junk');
    const got = await run(['api']);
    expect(got.map((r) => [r.status, r.reason])).toEqual([['cloned', 'retried after an interrupted clone']]);
    expect(readFileSync(join(repos, 'api', 'a.txt'), 'utf8')).toBe('one\n');
    expect(existsSync(partial('api'))).toBe(false);
  });

  it('a clean clone has no retry note and leaves no partial', async () => {
    const got = await run(['api']);
    expect(got[0].reason).toBe('');
    expect(existsSync(partial('api'))).toBe(false);
  });

  it('clones into the partial folder and renames only on success', async () => {
    const targets: string[] = [];
    const g: RepoGit = async (cwd, args) => {
      if (args[0] === 'clone') {
        targets.push(args[args.length - 1]);
        // The final folder does not exist while the clone runs.
        expect(existsSync(join(repos, 'api'))).toBe(false);
      }
      return repoGit(cwd, args);
    };
    await run(['api'], { git: g });
    expect(targets).toEqual(['.api.partial']);
    // A failed clone leaves nothing at the final path, and the partial is cleaned.
    const fail: RepoGit = async (cwd, args) => {
      if (args[0] === 'clone') {
        mkdirSync(join(cwd, args[args.length - 1]));
        writeFileSync(join(cwd, args[args.length - 1], 'half'), 'x');
        return { code: 128, stdout: '', stderr: 'fatal: early EOF' };
      }
      return repoGit(cwd, args);
    };
    const got = await cloneRepos([clone('web')], { base: remote, git: fail });
    expect(got[0].status).toBe('failed');
    expect(existsSync(join(repos, 'web'))).toBe(false);
    expect(existsSync(partial('web'))).toBe(false);
  });

  it('still refuses a folder holding anything else, even beside a partial', async () => {
    mkdirSync(partial('api'));
    mkdirSync(join(repos, 'api'));
    writeFileSync(join(repos, 'api', 'mine.txt'), 'keep\n');
    const got = await run(['api']);
    expect(got[0].status).toBe('failed');
    expect(got[0].reason).toContain('left alone');
    expect(readFileSync(join(repos, 'api', 'mine.txt'), 'utf8')).toBe('keep\n');
  });

  it('refuses a clone path that is a partial name', () => {
    expect(parseRepoClones(JSON.stringify([{ repository: 'acme/api', path: '/repos/.api.partial' }])).clones).toEqual([]);
  });
});

describe('scrubReason', () => {
  it('removes tokens, credential urls and headers, even without the scrubber', () => {
    const text = `fatal: unable to access 'https://x-access-token:${TOKEN}@github.com/acme/api.git/': Authorization: basic QUJD ${TOKEN}`;
    const got = scrubReason(text);
    expect(got).not.toContain(TOKEN);
    expect(got).not.toContain('QUJD');
    expect(got).not.toContain('x-access-token');
    expect(scrubReason('fatal: could not read https://user:hunter2@github.com/acme/api.git')).not.toContain('hunter2');
    expect(scrubReason('secret-xyz here', (s) => s.replace('secret-xyz', '[redacted]'))).toBe('[redacted] here');
    expect(scrubReason('a'.repeat(1000)).length).toBe(300);
  });
});

describe('sendRepoCloneReport', () => {
  it('retries until the stream is up and gives up when stopped', async () => {
    let calls = 0;
    const sent: string[] = [];
    await sendRepoCloneReport({ repository: 'a/b' } as never, (r) => (++calls < 3 ? false : (sent.push(r.repository), true)), () => false, 10, 1);
    expect(sent).toEqual(['a/b']);
    let n = 0;
    await sendRepoCloneReport({ repository: 'a/b' } as never, () => (n++, false), () => true, 10, 1);
    expect(n).toBe(0);
  });
});
