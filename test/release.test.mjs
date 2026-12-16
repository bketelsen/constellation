// A release starts only by the owner's act, and its files are what the machines expect (ADR-0027).
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, join, resolve } from 'node:path';
import { test } from 'node:test';

const read = (file) => readFileSync(file, 'utf8');
const workflow = read('.github/workflows/release.yml');
// The text of each job, by its name.
const jobs = Object.fromEntries(workflow.split(/^jobs:\n/m)[1].split(/^(?=  [a-z]+:$)/m)
  .filter((job) => /^  [a-z]+:$/m.test(job)).map((job) => [/^ +([a-z]+):/m.exec(job.replace(/^ *#.*\n/gm, ''))[1], job]));

test('only a tag of the owner starts a release', () => {
  assert.equal(/^on:\n((?: .*\n)+)/m.exec(workflow)[1], '  push:\n    tags:\n      - "v[0-9]+.[0-9]+.[0-9]+"\n');
  assert.match(jobs.allowed, /^    if: github\.event\.deleted == false && github\.actor == github\.repository_owner && github\.triggering_actor == github\.repository_owner$/m);
  assert.match(jobs.build, /^    needs: allowed$/m);
  assert.match(jobs.publish, /^    needs: build$/m);
  assert.match(jobs.publish, /^    environment: release$/m);
});

test('only the job that publishes may write, and it runs no code of the repository', () => {
  assert.deepEqual(Object.keys(jobs), ['allowed', 'build', 'publish']);
  assert.match(workflow, /^permissions: \{\}$/m);
  const rights = (job) => /^    permissions:\n((?:      .*\n)+)/m.exec(job)[1].trim().split(/\n\s*/);
  assert.deepEqual(rights(jobs.allowed), ['contents: read', 'actions: read']);
  assert.deepEqual(rights(jobs.build), ['contents: read']);
  assert.deepEqual(rights(jobs.publish), ['contents: write', 'id-token: write', 'attestations: write']);
  assert.doesNotMatch(jobs.publish, /checkout|make |scripts\//);
  assert.doesNotMatch(workflow, /run:.*\$\{\{/);
  // Without pipefail, which is the default, the failure of a command before a pipe is not seen.
  assert.doesNotMatch(jobs.publish, / \| /);
});

// The install scripts and the updater put in place what these lists name.
for (const [role, unit] of [['hub', 'constellation-hub'], ['runner', 'constellation-runner']]) {
  test(`the list of files for the ${role} is complete`, () => {
    const files = read(`deploy/${role}/files`).split('\n').filter((line) => line && !line.startsWith('#')).map((line) => line.split(' '));
    const sources = files.map(([source]) => source);
    const script = read('scripts/release.sh');
    for (const source of sources) {
      if (source.startsWith('deploy/')) assert.ok(existsSync(source), source);
      else assert.match(script, new RegExp(`\\./cmd/${source}\\b|\\$out/${source}"|bin/${source}"`), `scripts/release.sh makes no ${source}`);
    }
    // create.sh puts them all in one folder.
    assert.equal(new Set(sources.map((source) => basename(source))).size, sources.length);
    const service = read(`deploy/${role}/${unit}.service`);
    assert.equal(/^ExecStart=(\S+)/m.exec(service)[1], files[0][1], 'the first is the program of the service');
    assert.equal(sources.at(-1), 'VERSION');
  });
}

test('the timer is installed and not enabled', () => {
  for (const file of ['deploy/hub/install.sh', 'deploy/runner/setup.sh', 'deploy/runner/create.sh']) {
    assert.doesNotMatch(read(file), /systemctl.*updater/, file);
  }
});

test('make bump makes no tag without a person at a terminal', () => {
  const dir = mkdtempSync(join(tmpdir(), 'bump-'));
  try {
    const git = (...args) => execFileSync('git', ['-C', join(dir, 'repo'), '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', ...args], { encoding: 'utf8' });
    mkdirSync(join(dir, 'repo'));
    execFileSync('git', ['init', '--quiet', '--bare', '--initial-branch=main', join(dir, 'origin')]);
    git('init', '--quiet', '--initial-branch=main');
    git('remote', 'add', 'origin', join(dir, 'origin'));
    writeFileSync(join(dir, 'repo', 'Makefile'), 'ci:\n\ttrue\n');
    git('add', '.');
    git('commit', '--quiet', '-m', 'feat: start');
    git('push', '--quiet', 'origin', 'main');
    // Everything else is as it has to be, and the answer comes on the input.
    mkdirSync(join(dir, 'bin'));
    writeFileSync(join(dir, 'bin', 'go'), '#!/bin/sh\necho v0.1.0\n', { mode: 0o755 });
    const run = spawnSync('sh', [resolve('scripts/bump.sh')], { cwd: join(dir, 'repo'), input: 'v0.1.0\n', encoding: 'utf8', env: { ...process.env, PATH: `${join(dir, 'bin')}:${process.env.PATH}` } });
    assert.notEqual(run.status, 0);
    assert.match(run.stderr, /only a person at a terminal/);
    assert.equal(git('ls-remote', '--tags', 'origin'), '');
  } finally {
    rmSync(dir, { recursive: true });
  }
});
