import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

// A registration that fails prints nothing. That must not cost a runner the token that it has.
test('token.sh keeps the old token when there is no new one', () => {
  const dir = mkdtempSync(join(tmpdir(), 'deploy-'));
  try {
    const file = join(dir, 'token.env');
    const run = (input) => spawnSync('sh', ['deploy/runner/token.sh', file], { input, encoding: 'utf8' });
    const old = 'CONSTELLATION_RUNNER_TOKEN=old\n';
    writeFileSync(file, old);
    for (const input of ['', 'id\n', 'id\n\n', '\ntoken\n']) {
      assert.notEqual(run(input).status, 0, JSON.stringify(input));
      assert.equal(readFileSync(file, 'utf8'), old, JSON.stringify(input));
    }
    const done = run('id\nsecret\n');
    assert.equal(done.status, 0, done.stderr);
    assert.equal(readFileSync(file, 'utf8'), 'CONSTELLATION_RUNNER_TOKEN=secret\n');
    assert.equal(statSync(file).mode & 0o777, 0o600);
    assert.doesNotMatch(done.stdout + done.stderr, /secret/);
    assert.deepEqual(readdirSync(dir), ['token.env']);
  } finally {
    rmSync(dir, { recursive: true });
  }
});

// The Hub asks its plugins to end. With systemd's default, they get the signal at the same time.
test('only the Hub gets the signal to stop', () => {
  assert.match(readFileSync('deploy/hub/constellation-hub.service', 'utf8'), /^KillMode=mixed$/m);
});
