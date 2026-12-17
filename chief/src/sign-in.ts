// The programs git-credential and gh in the shell of the chief, which github.ts puts there. They ask the service for the sign-in each time.
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { request } from "node:http";
import { delimiter, join } from "node:path";
import { about, type SignIn } from "./github.ts";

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

main(process.argv.slice(2)).then(
  (code) => (process.exitCode = code),
  (error: unknown) => {
    console.error(`the chief's service gives no sign-in: ${String(error instanceof Error ? error.message : error)}`);
    process.exitCode = 1;
  },
);
