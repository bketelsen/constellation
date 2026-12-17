// git and gh in the shell of the chief. They ask the service for what they sign in with, each time, because a token of GitHub lives for an
// hour and is for one repository. A push goes to the Hub, which has the right to push (internal/hub/chiefgit.go).
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { delimiter, extname, join } from "node:path";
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
  // Beside this file, also in a release, where both are .mjs.
  const program = fileURLToPath(new URL(`sign-in${extname(import.meta.url)}`, import.meta.url));
  const quoted = [process.execPath, program].map((s) => `'${s.replaceAll("'", "'\\''")}'`).join(" ");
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
