// The pi sidecar: one process per task, started by the runner, speaking the
// sidecar protocol (schema/sidecar.schema.json) as newline-delimited JSON-RPC
// on stdio.
import { readModelAuth } from "./auth.ts";
import { RpcPeer } from "./rpc.ts";
import { Session } from "./session.ts";

// Without this option, any program of this user can open Node's debugger in this
// process with SIGUSR1, and read the model keys. Node reads it before it runs
// any code, so the sidecar cannot set it, only refuse to work without it.
const noDebugger = "--disable-sigusr1";
if (!process.execArgv.includes(noDebugger)) throw new Error(`the sidecar runs only as its executable or as: node ${noDebugger}`);

// stdout carries protocol frames only: what pi or a library prints goes to stderr.
const writeFrame = process.stdout.write.bind(process.stdout);
process.stdout.write = process.stderr.write.bind(process.stderr) as typeof process.stdout.write;
console.log = console.info = console.debug = console.error;

const rpc = new RpcPeer((line) => writeFrame(line));
const session = new Session(rpc, readModelAuth(process.argv));

function exit(code: number): never {
  try {
    session.dispose();
  } finally {
    process.exit(code);
  }
}

rpc.listen(
  process.stdin,
  {
    initialize: (params) => session.initialize(params),
    prompt: (params) => session.prompt(params),
    shutdown: async () => {
      setImmediate(() => exit(0)); // after the reply
      return {};
    },
  },
  () => exit(0), // the runner is gone
);
process.stdout.on("error", () => exit(1));
process.on("SIGTERM", () => exit(143));
process.on("SIGINT", () => exit(130));
