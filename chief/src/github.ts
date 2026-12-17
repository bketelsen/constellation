// git and gh in the shell of the chief. They ask the service for what they sign in with, each time, because a token of GitHub lives for an
// hour and is for one repository. A push goes to the Hub, which has the right to push (internal/hub/chiefgit.go).
import { spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { request } from "node:http";
import { delimiter, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { GitAccess } from "@constellation/schema/runner";
import { ask, type Hub } from "./hub.ts";

export interface SignIn {
  username: string;
  password: string;
}

const repository = /^\/?([A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9._-]+?)(?:\.git)?(?:\/.*)?$/;
/** A token is used again for so long. */
const fresh = 45 * 60_000;

/** Gives the sign-in for the host and the path of an https address, or of the Hub, and undefined for one that is not ours to sign in to. */
export function signIns(hub: Hub, clock: () => Date): (host: string, path: string) => Promise<SignIn | undefined> {
  const kept = new Map<string, { password: string; until: number }>();
  return async (host, path) => {
    if (host === new URL(hub.url).host) return { username: "chief", password: hub.token };
    const repo = repository.exec(path)?.[1]?.toLowerCase();
    if (host !== "github.com" || !repo) return undefined;
    let found = kept.get(repo);
    if (!found || found.until <= clock().getTime()) {
      const { token } = JSON.parse(await ask(hub, "POST", `/v1/github/${repo}/access`)) as GitAccess;
      kept.set(repo, (found = { password: token, until: clock().getTime() + fresh }));
    }
    return { username: "x-access-token", password: found.password };
  };
}

/** Puts the two programs into a folder, and returns what the session needs in its environment to find them. */
export function install(folder: string, socket: string, hub: Hub, environment: NodeJS.ProcessEnv): Record<string, string> {
  mkdirSync(folder, { recursive: true });
  const quoted = [process.execPath, fileURLToPath(import.meta.url)].map((s) => `'${s.replaceAll("'", "'\\''")}'`).join(" ");
  for (const name of ["gh", "git-credential"]) {
    const path = join(folder, name);
    writeFileSync(path, `#!/bin/sh\nexec ${quoted} ${name} "$@"\n`);
    chmodSync(path, 0o700);
  }
  const config = [
    ["credential.helper", ""], // not those of the machine
    ["credential.helper", join(folder, "git-credential")],
    ["credential.useHttpPath", "true"],
    ...["https://github.com/", "git@github.com:", "ssh://git@github.com/"].map((from) => [`url.${hub.url}/v1/git/.pushInsteadOf`, from]),
    ...["git@github.com:", "ssh://git@github.com/"].map((from) => ["url.https://github.com/.insteadOf", from]),
    ["user.name", "Constellation chief"],
    ["user.email", "chief@constellation.invalid"],
  ];
  return {
    PATH: [folder, environment.PATH ?? "/usr/bin:/bin"].join(delimiter),
    CHIEF_SOCKET: socket,
    CHIEF_BIN: folder,
    GIT_TERMINAL_PROMPT: "0",
    GH_PROMPT_DISABLED: "1",
    GIT_CONFIG_COUNT: String(config.length),
    ...Object.fromEntries(config.flatMap(([key, value], i) => [[`GIT_CONFIG_KEY_${i}`, key!], [`GIT_CONFIG_VALUE_${i}`, value!]])),
  };
}

/** Which repository a command of gh is about, as gh itself finds it. named is GH_REPO. */
export function about(args: string[], remote: () => string, named?: string): string | undefined {
  const flag = args.findIndex((a) => a === "-R" || a === "--repo");
  const short = args.find((a) => /^(-R.|--repo=)/.test(a))?.replace(/^(-R=?|--repo=)/, "");
  const inPath = (args[0] === "api" || args[0] === "repo") && args.map((a) => /^\/?(?:repos\/)?([^/\s]+\/[^/\s?]+)/.exec(a)?.[1]).find((r) => r);
  const address = args.map((a) => /^https:\/\/github\.com\/([^/\s]+\/[^/\s]+)/.exec(a)?.[1]).find((r) => r);
  const found = (flag >= 0 ? args[flag + 1] : short) ?? (address || inPath || named || remote().replace(/^.*github\.com[:/]/, ""));
  return repository.exec(found.replace(/^https:\/\/github\.com\/|^github\.com\//, ""))?.[1];
}

async function fromService(host: string, path: string): Promise<SignIn | undefined> {
  return new Promise((done, failed) => {
    const asked = request({ socketPath: process.env.CHIEF_SOCKET, method: "POST", path: "/sign-in" }, async (answer) => {
      let text = "";
      for await (const part of answer) text += part;
      if (answer.statusCode === 200) done(JSON.parse(text) as SignIn);
      else if (answer.statusCode === 404) done(undefined);
      else failed(new Error(text.trim()));
    });
    asked.on("error", failed).end(JSON.stringify({ host, path }));
  });
}

async function main([program, ...args]: string[]): Promise<number> {
  if (program === "git-credential") {
    if (args[0] !== "get") return 0; // nothing is stored
    const asked = new Map(readFileSync(0, "utf8").split("\n").map((l) => l.split(/=(.*)/s, 2) as [string, string]));
    const host = asked.get("host") ?? "";
    // A token for GitHub must not travel where others can read it. The Hub is on this machine, or at https too.
    if (asked.get("protocol") !== "https" && host === "github.com") return 0;
    const found = await fromService(host, asked.get("path") ?? "");
    if (found) process.stdout.write(`username=${found.username}\npassword=${found.password}\n`);
    return 0;
  }
  const repo = about(args, () => spawnSync("git", ["remote", "get-url", "origin"], { encoding: "utf8" }).stdout?.trim() ?? "", process.env.GH_REPO);
  const found = repo ? await fromService("github.com", repo) : undefined;
  const rest = Object.fromEntries(Object.entries(process.env).filter(([name]) => !/^(GH|GITHUB)_(ENTERPRISE_)?TOKEN$|^GH_HOST$/.test(name)));
  const bin = process.env.CHIEF_BIN ?? "";
  const PATH = (process.env.PATH ?? "").split(delimiter).filter((p) => p !== bin).join(delimiter);
  // Never with a sign-in of the machine, which could merge.
  const { status, error } = spawnSync("gh", args, { stdio: "inherit", env: { ...rest, PATH, GH_CONFIG_DIR: join(bin, "gh-config"), ...(found ? { GH_TOKEN: found.password } : {}) } });
  if (error) console.error(`gh does not start: ${error.message}`);
  return status ?? 1;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  main(process.argv.slice(2)).then(
    (code) => (process.exitCode = code),
    (error: unknown) => {
      console.error(`the chief's service gives no sign-in: ${String(error instanceof Error ? error.message : error)}`);
      process.exitCode = 1;
    },
  );
}
