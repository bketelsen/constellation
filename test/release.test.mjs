// A release starts only by the owner's act, and its files are what the machines expect (ADR-0027).
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { cpSync, existsSync, mkdtempSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, join, resolve } from 'node:path';
import { test } from 'node:test';

const read = (file) => readFileSync(file, 'utf8');
// The workflow as it has to be, without its comments and the commits of the actions. Whoever
// changes it says so here too, so nothing comes in unseen: a job, a right, an input, a command.
// - The actor and the commit are checked before anything is built (`allowed`).
// - Only `publish` may write. It waits for the environment and runs nothing from the repository.
// - No cache and no credentials reach the jobs that run code. No expression is inside a command.
// - The job that publishes has no pipe: without pipefail, a failure before it is not seen.
const expected = String.raw`name: Release
on:
  push:
    tags:
      - "v[0-9]+.[0-9]+.[0-9]+"
permissions: {}
concurrency:
  group: release
  cancel-in-progress: false
jobs:
  allowed:
    if: github.event.deleted == false && github.actor == github.repository_owner && github.triggering_actor == github.repository_owner
    runs-on: ubuntu-latest
    timeout-minutes: 5
    permissions:
      contents: read
      actions: read
    steps:
      - uses: actions/checkout
        with:
          persist-credentials: false
          fetch-depth: 0
      - name: The commit is on main, and CI passed there
        run: |
          git merge-base --is-ancestor "$GITHUB_SHA" origin/main
          runs=$(gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yml --branch main --event push \
            --commit "$GITHUB_SHA" --status success --json databaseId --jq length)
          if [ "$runs" -lt 1 ]; then echo "CI has not passed for $GITHUB_SHA on main" >&2; exit 1; fi
        env:
          GH_TOKEN: ${'$'}{{ github.token }}
  build:
    needs: allowed
    strategy:
      matrix:
        include:
          - arch: amd64
            runner: ubuntu-latest
          - arch: arm64
            runner: ubuntu-24.04-arm
    runs-on: ${'$'}{{ matrix.runner }}
    timeout-minutes: 15
    permissions:
      contents: read
    steps:
      - uses: actions/checkout
        with:
          persist-credentials: false
      - uses: jdx/mise-action
        with:
          install: true
          install_args: node go
          cache: false
      - run: npm ci --ignore-scripts
      - run: make release-files VERSION="$GITHUB_REF_NAME"
      - uses: actions/upload-artifact
        with:
          name: release-${'$'}{{ matrix.arch }}
          path: dist/constellation_*.tar.gz
          if-no-files-found: error
          retention-days: 7
  publish:
    needs: build
    runs-on: ubuntu-latest
    timeout-minutes: 10
    environment: release
    permissions:
      contents: write
      id-token: write
      attestations: write
    steps:
      - uses: actions/download-artifact
        with:
          pattern: release-*
          merge-multiple: true
          path: files
      - name: Both archives are there
        working-directory: files
        run: |
          sha256sum "constellation_${'$'}{GITHUB_REF_NAME}_linux_amd64.tar.gz" "constellation_${'$'}{GITHUB_REF_NAME}_linux_arm64.tar.gz" >SHA256SUMS
          cat SHA256SUMS
      - uses: actions/attest
        id: attest
        with:
          subject-path: files/constellation_*.tar.gz
      - name: Publish
        working-directory: files
        run: |
          cp "$BUNDLE" "constellation_${'$'}{GITHUB_REF_NAME}.attestation.json"
          gh release create "$GITHUB_REF_NAME" --repo "$GITHUB_REPOSITORY" --verify-tag --title "$GITHUB_REF_NAME" --generate-notes \
            SHA256SUMS constellation_*
        env:
          BUNDLE: ${'$'}{{ steps.attest.outputs.bundle-path }}
          GH_TOKEN: ${'$'}{{ github.token }}
`;

test('the release workflow is what it has to be, line by line', () => {
  const found = read('.github/workflows/release.yml').replace(/^ *#.*\n|^\n/gm, '')
    .replace(/^( *- uses: [\w./-]+)@[0-9a-f]{40} # v\d+\.\d+\.\d+$/gm, '$1');
  assert.equal(found, expected);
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
    assert.equal(sources[0], basename(files[0][1]), 'the updater finds it in the release by this name');
    assert.equal(sources.at(-1), 'VERSION');
  });
}

test('the timer is installed and not enabled', () => {
  for (const file of ['deploy/hub/install.sh', 'deploy/runner/setup.sh', 'deploy/runner/create.sh']) {
    assert.doesNotMatch(read(file), /systemctl.*updater/, file);
  }
});

// A folder for a test with made-up programs, in which a script finds no others than these and `more`.
const scratch = (t, programs, more = []) => {
  const dir = mkdtempSync(join(tmpdir(), 'release-'));
  t.after(() => rmSync(dir, { recursive: true }));
  mkdirSync(join(dir, 'bin'));
  for (const [name, text] of Object.entries(programs)) writeFileSync(join(dir, 'bin', name), `#!/bin/sh\n${text}\n`, { mode: 0o755 });
  for (const name of more) symlinkSync(execFileSync('sh', ['-c', `command -v ${name}`], { encoding: 'utf8' }).trim(), join(dir, 'bin', name));
  return dir;
};

for (const [role, programs] of [['hub', ['hubd', 'hub', 'chief.tar.gz']], ['runner', ['runner', 'constellation-sidecar']]]) {
  test(`the install script of the ${role} changes nothing when a file is missing`, (t) => {
    const sources = read(`deploy/${role}/files`).split('\n').filter((line) => line && !line.startsWith('#')).map((line) => line.split(' ')[0]);
    for (const missing of [...sources.filter((source) => !['updater', 'gh', 'VERSION', 'hubd', 'hub'].includes(source)), '']) {
      // Each change that the script could make is only a word in `did`.
      const change = 'echo "$0 $*" >>"$DID"; exit 9';
      const dir = scratch(t, Object.fromEntries(['getent', 'install', 'apt-get', 'mv', 'rm', 'systemctl'].map((name) => [name, change])), ['sh', 'dirname', 'sed', 'uname', 'cat']);
      const did = join(dir, 'did');
      writeFileSync(did, '');
      const flat = role === 'runner';
      for (const source of [...programs, ...sources.filter((name) => name.startsWith('deploy/'))].filter((name) => name !== missing)) {
        const to = join(dir, flat ? `deploy/${basename(source)}` : source.startsWith('deploy/') ? source : `programs/${source}`);
        mkdirSync(join(to, '..'), { recursive: true });
        writeFileSync(to, '');
      }
      const here = join(dir, flat ? 'deploy' : 'deploy/hub');
      const script = flat ? 'setup.sh' : 'install.sh';
      for (const name of ['files', script]) if (name !== missing.split('/').at(-1)) cpSync(`deploy/${role}/${name}`, join(here, name));
      if (missing === `deploy/${role}/${script}`) continue; // it cannot run
      const run = spawnSync(join(dir, 'bin/sh'), [join(here, script), ...(flat ? ['192.0.2.1', 'hub.example'] : [join(dir, 'programs')])], { encoding: 'utf8', env: { PATH: join(dir, 'bin'), DID: did } });
      assert.notEqual(run.status, 0);
      if (missing) assert.match(run.stderr, new RegExp(`this file is missing: ${missing}\n`));
      assert.equal(read(did) === '', missing !== '', `without ${missing || 'nothing'}: ${run.stderr}${read(did)}`);
    }
  });
}

// The ruleset that the design document tells the owner to make.
const kept = JSON.parse(/rulesets --input - <<'END'\n(\{\n[^]*?\n\})\nEND/.exec(read('docs/design/updater.md'))[1]);
// gh answers for a repository with this one ruleset, or with none. The list of them says what `kept` is.
const gh = (ruleset) => `case $2 in
  */rulesets\\?*) echo '${JSON.stringify(ruleset ? [{ id: 7, target: kept.target, enforcement: kept.enforcement }] : [])}' ;;
  */rulesets/7) echo '${JSON.stringify({ id: 7, ...ruleset })}' ;;
  *) exit 1 ;;
esac`;

test('make bump needs the ruleset for the tags', (t) => {
  for (const [name, ruleset] of Object.entries({
    'no ruleset': null,
    'a ruleset for branches': { ...kept, target: 'branch' },
    'a ruleset that is only tried out': { ...kept, enforcement: 'evaluate' },
    'other tags': { ...kept, conditions: { ref_name: { include: ['refs/tags/w*'], exclude: [] } } },
    'an exception': { ...kept, conditions: { ref_name: { include: ['~ALL'], exclude: ['refs/tags/v0*'] } } },
    'no rule for new tags': { ...kept, rules: kept.rules.slice(1) },
    'an App that may': { ...kept, bypass_actors: [...kept.bypass_actors, { actor_type: 'Integration', actor_id: 1 }] },
    'another role': { ...kept, bypass_actors: [{ actor_type: 'RepositoryRole', actor_id: 4 }] },
    'no word about who may': { ...kept, bypass_actors: undefined },
    'who may is no list': { ...kept, bypass_actors: { length: 1, 0: kept.bypass_actors[0] } },
    'rules that are no list': { ...kept, rules: { creation: true } },
    'tags that are no list': { ...kept, conditions: { ref_name: { include: 'refs/tags/v*', exclude: [] } } },
    'no word about the tags': { ...kept, conditions: undefined },
  })) {
    const dir = scratch(t, { gh: gh(ruleset) });
    const run = spawnSync('sh', ['scripts/bump.sh'], { encoding: 'utf8', env: { ...process.env, PATH: `${join(dir, 'bin')}:${process.env.PATH}` } });
    assert.notEqual(run.status, 0);
    assert.match(run.stderr, /no active ruleset/, name);
  }
});

test('make bump makes no tag without a person at a terminal', (t) => {
  const dir = scratch(t, { go: 'echo v0.1.0', gh: gh(kept) });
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
  const run = spawnSync('sh', [resolve('scripts/bump.sh')], { cwd: join(dir, 'repo'), input: 'v0.1.0\n', encoding: 'utf8', env: { ...process.env, PATH: `${join(dir, 'bin')}:${process.env.PATH}` } });
  assert.notEqual(run.status, 0);
  assert.match(run.stderr, /only a person at a terminal/);
  assert.equal(git('ls-remote', '--tags', 'origin'), '');
});
