import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, utimesSync, writeFileSync } from 'node:fs';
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

// A packet that the kernel itself sends has no user. A rule for "not this user" does not match it, and then it would be refused, for the
// whole machine.
test('the firewall of the chief sees only what its user sends', () => {
  const rules = readFileSync('deploy/chief/firewall.nft', 'utf8').replace(/#.*/g, '');
  const output = /chain output \{([^}]*)\}/.exec(rules)[1].trim().split('\n').map((l) => l.trim());
  assert.deepEqual(output, ['type filter hook output priority 0; policy accept;', 'meta skuid "constellation-chief" goto chief']);
  // What arrives is only looked at when it has the mark that the chain of this user gives. Ports alone can be those of somebody else too.
  const arrives = /chain arrives \{([^}]*)\}/.exec(rules)[1].trim().split('\n').map((l) => l.trim());
  assert.deepEqual(arrives, ['type filter hook input priority 0; policy accept;', 'iifname "lo" meta mark 0x1d0e goto own']);
  assert.equal(rules.match(/hook/g).length, 2);
  assert.doesNotMatch(rules, /flush ruleset/);
});

test('the firewall of the chief opens nothing on its machine or a private network that is not named', () => {
  const rules = readFileSync('deploy/chief/firewall.nft', 'utf8').replace(/#.*/g, '');
  const chief = /chain chief \{\n([^]*?)\n  \}/.exec(rules)[1].split('\n').map((l) => l.trim());
  const open = chief.filter((rule) => /\baccept\b/.test(rule) && !/^ip6? daddr (@|127\.0\.0\.(1|53) )/.test(rule));
  // The programs of the chief reach each other. A new connection is marked, and is refused when it arrives at somebody else's program.
  assert.deepEqual(open, [
    'oifname "lo" tcp flags & (syn | ack) == syn tcp dport 32768-60999 meta mark set 0x1d0e accept',
    'oifname "lo" tcp flags & (syn | ack) != syn tcp dport 32768-60999 accept',
  ]);
  // What is left after these is the internet: not a private network, nor many machines at once.
  const closed = chief.filter((rule) => rule.endsWith('reject')).join(' ');
  for (const range of ['10.0.0.0/8', '100.64.0.0/10', '127.0.0.0/8', '169.254.0.0/16', '172.16.0.0/12', '192.168.0.0/16', '224.0.0.0/3', '::1', 'fc00::/7', 'fe80::/10', 'ff00::/8']) assert.ok(closed.includes(` ${range}`), range);
  const own = /chain own \{\n([^]*?)\n  \}/.exec(rules)[1].split('\n').map((l) => l.trim());
  assert.deepEqual(own, ['socket cgroupv2 level 2 "system.slice/constellation-chief.service" accept', 'reject with tcp reset']);
});

test('the chief starts only behind its firewall, and with the Hub', () => {
  const unit = readFileSync('deploy/chief/constellation-chief.service', 'utf8');
  assert.match(unit, /^ExecStartPre=\+\/usr\/sbin\/nft -f \/usr\/local\/lib\/constellation\/chief\.nft$/m);
  assert.match(unit, /^PartOf=constellation-hub\.service$/m);
  assert.match(unit, /^WantedBy=constellation-hub\.service$/m);
  // A chief that does not stop must not hold up the Hub.
  assert.doesNotMatch(unit, /^(After|Before|Requires|BindsTo)=.*constellation-hub/m);
  assert.match(unit, /^TimeoutStopSec=15$/m);
  assert.match(unit, /^MemoryMax=50%\nMemorySwapMax=0$/m);
  // The updater of the Hub brings all that it needs.
  const files = readFileSync('deploy/hub/files', 'utf8');
  for (const name of ['constellation-chief.service', 'chief.nft', 'chief-start', 'chief.tar.gz']) assert.match(files, new RegExp(`/${name.replaceAll('.', '\\.')} 0`));
  assert.doesNotMatch(files, / hand$/m);
});

test('the chief keeps the version that ran before, for a step back', () => {
  const dir = mkdtempSync(join(tmpdir(), 'deploy-'));
  const program = (file, body) => (writeFileSync(file, `#!/bin/sh\n${body}\n`), chmodSync(file, 0o755));
  try {
    const release = join(dir, 'chief.tar.gz');
    const home = join(dir, 'home');
    const start = readFileSync('deploy/chief/start.sh', 'utf8');
    const node = /^node=(.*)$/m.exec(start)[1];
    const made = (text) => `${createHash('sha256').update(text).digest('hex').slice(0, 16)}-node-${node}`;
    ['one', 'two', 'three'].forEach((text, i) => {
      const at = join(home, 'program', made(text));
      mkdirSync(join(at, 'node/bin'), { recursive: true });
      program(join(at, 'node/bin/node'), `echo ${text}`);
      writeFileSync(join(at, 'complete'), '');
      utimesSync(join(at, 'complete'), i + 1, i + 1);
    });
    mkdirSync(join(home, 'program/half-of-a-download'));
    mkdirSync(join(dir, 'bin'));
    program(join(dir, 'bin/id'), 'echo constellation-chief');
    program(join(dir, 'start'), start.replaceAll('/var/lib/constellation-chief', home).replaceAll('/usr/local/lib/constellation/chief.tar.gz', release));
    const run = (text) => {
      writeFileSync(release, text);
      const { stdout, stderr } = spawnSync(join(dir, 'start'), { encoding: 'utf8', env: { PATH: `${dir}/bin:${process.env.PATH}` } });
      assert.equal(stdout, `${text}\n`, stderr);
      return readdirSync(join(home, 'program')).sort();
    };
    assert.deepEqual(run('three'), [made('three'), made('two')].sort()); // an update
    assert.deepEqual(run('two'), [made('three'), made('two')].sort()); // the step back, without a download
    rmSync(join(home, 'program', made('three')), { recursive: true });
    assert.deepEqual(run('two'), [made('two')]); // there is none before it
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
