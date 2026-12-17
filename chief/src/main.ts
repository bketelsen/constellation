// The service of the chief (docs/design/chief-session.md). Its settings are in the environment:
// CHIEF_HOME, its folder; CHIEF_SOCKET, where the Hub reaches it; CHIEF_MODEL; CHIEF_CLAUDE, the program of Claude Code; CHIEF_HUB, the address of
// the Hub; CHIEF_TOKEN, what "hubd token chief" has printed; and CHIEF_DOCS, the folder with the documentation of this version.
import { chmodSync, mkdirSync, rmSync } from "node:fs";
import type { Tap } from "@constellation/schema/api";
import { claude } from "./agent.ts";
import { Chat } from "./chat.ts";
import { install, signIns } from "./github.ts";
import { job } from "./job.ts";
import { serve } from "./server.ts";
import { Taps } from "./taps.ts";

function setting(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set`);
  return value;
}

const log = (line: string) => console.error(line);
process.umask(0o077);
const home = setting("CHIEF_HOME");
const socket = setting("CHIEF_SOCKET");
const program = process.env.CHIEF_CLAUDE;
const folder = `${home}/work`;
const hub = process.env.CHIEF_HUB ? { url: process.env.CHIEF_HUB.replace(/\/$/, ""), token: setting("CHIEF_TOKEN") } : undefined;
delete process.env.CHIEF_TOKEN; // no program that it starts needs it
mkdirSync(folder, { recursive: true });

const chat = new Chat({
  folder: `${home}/conversations`,
  model: process.env.CHIEF_MODEL || "opus",
  now: () => new Date(),
  start: (start) => claude(start, { folder, job: job(process.env.CHIEF_DOCS), log, ...(program ? { claude: program } : {}), ...(hub ? { hub, asked: (conversation: string, tap: Tap) => taps?.watch(conversation, tap), env: install(`${home}/bin`, socket, hub, process.env) } : {}) }),
  log,
});
const taps = hub && new Taps(hub, (conversation, text) => chat.note(conversation, text));
rmSync(socket, { force: true }); // of a service that was killed
const server = serve(chat, log, hub && signIns(hub, () => new Date()));
server.listen(socket, () => {
  chmodSync(socket, 0o660); // the folder says who gets here
  chat.recover();
  log(`the chief listens on ${socket}`);
});
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.once(signal, () => {
    server.close();
    server.closeAllConnections();
    taps?.close();
    chat.close();
    setImmediate(() => process.exit(0)); // after the session has been told
  });
}
