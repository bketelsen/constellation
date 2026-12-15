// The model's credentials. They come from the runner through a pipe and stay in
// this process's memory: the agent's commands get this process's environment
// and can read its command line.
import { closeSync, readFileSync } from "node:fs";
import { InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { ModelRuntime } from "@earendil-works/pi-coding-agent";
import type * as wire from "@constellation/schema/sidecar";
import { parseExact } from "@constellation/schema/wire";
import { errorCode, RpcError } from "./rpc.ts";
import { scriptedModel } from "./scripted.ts";

/** An API key for each model provider, by pi's provider id. */
export type ModelAuth = ReadonlyMap<string, string>;

/**
 * Reads the keys from the file descriptor in --model-auth-fd=<number>, to the
 * end, and closes it. Call it before anything can start a command.
 */
export function readModelAuth(args: string[]): ModelAuth {
  const option = "--model-auth-fd=";
  const given = args.find((arg) => arg.startsWith(option));
  if (given === undefined) return new Map();
  const fd = Number(given.slice(option.length));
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
