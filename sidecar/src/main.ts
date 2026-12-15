// The pi sidecar: one process per task, started by the runner, speaking the
// sidecar protocol (schema/sidecar.schema.json) as newline-delimited JSON-RPC
// on stdio.
import { readModelAuth } from "./auth.ts";
import { RpcPeer } from "./rpc.ts";
import { Session } from "./session.ts";

// Without these options, any program of this user can open Node's debugger in
// this process with SIGUSR1, or have it load a module from ~/.node_modules, and
// so get the model keys. Node reads them before it runs any code, so the sidecar
// cannot set them, only refuse to work without them.
const options = ["--disable-sigusr1", "--no-global-search-paths"];
if (!options.every((option) => process.execArgv.includes(option))) throw new Error(`the sidecar runs only as its executable or as: node ${options.join(" ")}`);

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
