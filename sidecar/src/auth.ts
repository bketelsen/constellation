// The model's credentials. They come from the runner through a socket and stay in
// this process's memory: the agent's commands get this process's environment
// and can read its command line.
import { closeSync, readFileSync, statSync } from "node:fs";
import { InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { ModelRuntime } from "@earendil-works/pi-coding-agent";
import type * as wire from "@constellation/schema/sidecar";
import { parseExact } from "@constellation/schema/wire";
import { errorCode, RpcError } from "./rpc.ts";
import { scriptedModel } from "./scripted.ts";

/** An API key for each model provider, by pi's provider id. */
export type ModelAuth = ReadonlyMap<string, string>;

/**
 * Reads the keys from the file descriptor in --model-auth-fd=<number>, which
 * the runner gives only when there are keys. Call it before anything can start
 * a command.
 */
export function readModelAuth(args: string[]): ModelAuth {
  const option = "--model-auth-fd=";
  const given = args.find((arg) => arg.startsWith(option));
  if (given === undefined) return new Map();
  requireClosedMemory();
  return readKeys(Number(given.slice(option.length)));
}

/**
 * Throws when a command of the agent, which runs as the same user, could read
 * this process's memory or bring it into a core dump. Linux closes a process
 * when its user may not read the program that it starts with. It then also
 * gives the process's files in /proc to root, which is how this sees it.
 */
function requireClosedMemory() {
  const filter = "/proc/self/coredump_filter";
  if (statSync(filter).uid === process.getuid!()) {
    throw new Error("refusing the model keys: other programs of this user can read this process's memory. The sidecar's executable (or node) must not be readable by the user that runs it, such as mode 0711 with another owner, and that user must not be root");
  }
  // Nobody but root can change the filter from here on.
  if (Number.parseInt(readFileSync(filter, "utf8"), 16) !== 0) {
    throw new Error(`refusing the model keys: a core dump could have them, because ${filter} is not 0`);
  }
}

/** Reads the keys from a file descriptor to the end and closes it. */
export function readKeys(fd: number): ModelAuth {
  const text = readFileSync(fd, "utf8");
  closeSync(fd);
  let keys: unknown;
  try {
    keys = parseExact(text);
  } catch {
    // The error of the parser can quote the text.
  }
  if (keys === null || typeof keys !== "object" || Array.isArray(keys) || Object.values(keys).some((key) => typeof key !== "string" || key === "")) {
    throw new Error("the model credentials are not a JSON object of API keys by provider");
  }
  return new Map(Object.entries(keys as Record<string, string>));
}

/** Returns the model with the credentials that its provider needs. */
export async function chooseModel(model: wire.Model, auth: ModelAuth) {
  if (model.kind === "scripted") {
    const modelRuntime = await inMemoryRuntime(new Map());
    const faux = scriptedModel(model.script ?? []);
    modelRuntime.registerNativeProvider(faux.provider);
    return { modelRuntime, model: faux.getModel() };
  }
  if (model.kind !== "pi") throw new RpcError(errorCode.invalidParams, `a ${model.kind} model does not run in this sidecar`);
  if (auth.size > 0 && !auth.has(model.provider!)) {
    throw new RpcError(errorCode.invalidParams, `the runner gave no credentials for ${model.provider}`);
  }
  // Without credentials from the runner: pi's own sign-in on this machine.
  const modelRuntime = auth.size > 0 ? await inMemoryRuntime(auth) : await ModelRuntime.create();
  const found = modelRuntime.getModel(model.provider!, model.id!);
  if (!found) throw new RpcError(errorCode.invalidParams, `unknown model ${model.provider}/${model.id}`);
  return { modelRuntime, model: found };
}

/** A runtime that neither reads nor writes pi's files on this machine. */
async function inMemoryRuntime(auth: ModelAuth): Promise<ModelRuntime> {
  const credentials = new InMemoryCredentialStore();
  for (const [provider, key] of auth) await credentials.modify(provider, async () => ({ type: "api_key", key }));
  return ModelRuntime.create({ credentials, modelsPath: null, refreshOnCreate: false });
}
