import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { Chat } from "../src/chat.ts";
import { about, install, signIns } from "../src/github.ts";
import type { Hub } from "../src/hub.ts";
import { serve } from "../src/server.ts";
import { Fake } from "./fake.ts";

test("git and gh sign in with what the service gives them", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "chief-"));
  t.after(() => rmSync(dir, { recursive: true }));
  const asked: string[] = [];
  let time = Date.UTC(2026, 11, 16);
  const hub: Hub = {
    url: "http://127.0.0.1:8484",
    token: "cst_chief_x",
    fetch: async (url) => {
      asked.push(String(url));
      return String(url).includes("/acme/") ? new Response(JSON.stringify({ token: `ghs_${asked.length}` })) : new Response("no project has it", { status: 404 });
    },
  };
  const socket = join(dir, "s");
  const server = serve(new Chat({ folder: join(dir, "c"), model: "opus", now: () => new Date(time), start: (s) => new Fake(s), log: () => {} }), () => {}, signIns(hub, () => new Date(time)));
  await new Promise<void>((done) => server.listen(socket, done));
  t.after(() => server.close());
  // A gh of the machine that says what it got.
  mkdirSync(join(dir, "machine"));
  writeFileSync(join(dir, "machine", "gh"), '#!/bin/sh\necho "${GH_TOKEN:-none}${GITHUB_TOKEN}${GH_ENTERPRISE_TOKEN}${GITHUB_ENTERPRISE_TOKEN}${GH_HOST} ${GH_CONFIG_DIR##*/} $*"\nexit 3\n');
  chmodSync(join(dir, "machine", "gh"), 0o755);
  const env = { ...process.env, GITHUB_TOKEN: "of-the-machine", GH_ENTERPRISE_TOKEN: "x", GITHUB_ENTERPRISE_TOKEN: "x", GH_HOST: "github.example.com", HOME: dir, PATH: `${join(dir, "machine")}:${process.env.PATH}` };
  Object.assign(env, install(join(dir, "bin"), socket, hub, env));
  const run = (program: string, args: string[], input = "", cwd = dir) =>
    new Promise<string>((done) => {
      const child = execFile(program, args, { env, cwd }, (error, out, err) => done(`${error?.code ?? 0} ${out}${err}`.trim()));
      child.stdin!.on("error", () => {}); // it has ended and read nothing
      child.stdin!.end(input);
    });
  const fill = (host: string, path: string) => run("git", ["credential", "fill"], `protocol=https\nhost=${host}\npath=${path}\n\n`);

  assert.match(await fill("github.com", "acme/web.git"), /^0 [^]*username=x-access-token\npassword=ghs_1$/);
  assert.match(await fill("github.com", "Acme/Web"), /password=ghs_1$/); // the same one again
  time += 46 * 60_000;
  assert.match(await fill("github.com", "acme/web.git"), /password=ghs_2$/);
  assert.match(await fill("127.0.0.1:8484", "v1/git/acme/web.git"), /username=chief\npassword=cst_chief_x$/);
  for (const host of ["example.com", "github.com.example.com"]) assert.doesNotMatch(await fill(host, "acme/web.git"), /password/);
  assert.doesNotMatch(await run("git", ["credential", "fill"], "protocol=http\nhost=github.com\npath=acme/web.git\n\n"), /password/);
  assert.equal(asked[0], "http://127.0.0.1:8484/v1/github/acme/web/access");

  const work = join(dir, "work");
  await run("git", ["init", "--quiet", work]);
  await run("git", ["remote", "add", "origin", "git@github.com:acme/web.git"], "", work);
  assert.equal(await run("git", ["remote", "get-url", "origin"], "", work), "0 https://github.com/acme/web.git");
  assert.equal(await run("git", ["remote", "get-url", "--push", "origin"], "", work), "0 http://127.0.0.1:8484/v1/git/acme/web.git");
  assert.equal(await run("gh", ["pr", "list"], "", work), "3 ghs_2 gh-config pr list");
  assert.equal(await run("gh", ["pr", "list", "-R", "acme/web"]), "3 ghs_2 gh-config pr list -R acme/web");
  assert.match(await run("gh", ["pr", "list", "-R", "other/x"]), /the chief's service gives no sign-in: 404 no project has it/);
  assert.equal(await run("gh", ["version"]), "3 none gh-config version");
});

test("which repository a command of gh is about", () => {
  const here = () => "https://github.com/acme/here.git";
  for (const [args, want] of [
    [["pr", "view", "7"], "acme/here"],
    [["pr", "view", "7", "-R", "acme/web"], "acme/web"],
    [["pr", "view", "7", "-Racme/web"], "acme/web"],
    [["pr", "view", "7", "--repo=https://github.com/acme/web"], "acme/web"],
    [["pr", "view", "https://github.com/acme/web/pull/7"], "acme/web"],
    [["api", "repos/acme/web/pulls?state=open"], "acme/web"],
    [["api", "/repos/acme/web/issues/7/comments", "-f", "body=see a/b"], "acme/web"],
    [["api", "-X", "POST", "repos/acme/web/issues"], "acme/web"],
    [["repo", "view", "acme/web"], "acme/web"],
    [["issue", "comment", "7", "--body", "look at either/or"], "acme/here"],
  ] as [string[], string][]) assert.equal(about(args, here), want, args.join(" "));
  assert.equal(about(["pr", "list"], here, "acme/web"), "acme/web");
  assert.equal(about(["pr", "list"], here, "github.com/acme/web"), "acme/web");
  assert.equal(about(["version"], () => ""), undefined);
});
