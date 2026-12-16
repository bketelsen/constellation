// Reads wire input: the TypeScript counterpart of pkg/wire, and the one place
// that validates a message against the contracts in schema/. The generated
// types do not check every rule of the schemas, so a program must pass every
// message that it receives through parseExact and then matches.
import { Ajv2020, type ValidateFunction } from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import apiSchema from "../../../schema/api.schema.json" with { type: "json" };
import eventsSchema from "../../../schema/events.schema.json" with { type: "json" };
import pluginSchema from "../../../schema/plugin.schema.json" with { type: "json" };
import projectSchema from "../../../schema/project.schema.json" with { type: "json" };
import runnerSchema from "../../../schema/runner.schema.json" with { type: "json" };
import sidecarSchema from "../../../schema/sidecar.schema.json" with { type: "json" };
import snapshotSchema from "../../../schema/snapshot.schema.json" with { type: "json" };
import type * as sidecar from "../src/sidecar.gen.ts";

export { parseExact } from "./json.ts";

const base = "https://github.com/bketelsen/constellation/schema/";

// strict catches unknown keywords and similar schema typos. strictRequired
// and strictTypes are off because conditional subschemas (if/then/not) name
// properties and use keywords whose type the parent declares, which is valid
// JSON Schema. Request ids are integer or string, hence allowUnionTypes.
const ajv = new Ajv2020({
  strict: true,
  strictRequired: false,
  strictTypes: false,
  allowUnionTypes: true,
  allErrors: true,
});
addFormats.default(ajv);
ajv.addKeyword("goJSONSchema");
for (const schema of [apiSchema, eventsSchema, pluginSchema, projectSchema, runnerSchema, sidecarSchema, snapshotSchema]) ajv.addSchema(schema);

/** The validator of a contract's root type, or of one of its definitions. */
export function validator(contract: string, def?: string): ValidateFunction {
  const ref = `${base}${contract}.schema.json${def ? `#/$defs/${def}` : ""}`;
  const validate = ajv.getSchema(ref);
  if (!validate) throw new Error(`no schema ${ref}`);
  return validate;
}

/** The sidecar contract's types that a program reads, each with its definition's name. */
interface SidecarTypes {
  Message: sidecar.Message;
  Response: sidecar.Response;
  Verdict: sidecar.Verdict;
}

/**
 * Checks a value from parseExact, never one parsed another way, against the
 * sidecar contract. Returns the reason why it does not match, or undefined.
 */
export function mismatch(type: keyof SidecarTypes, value: unknown): string | undefined {
  const validate = validator("sidecar", type === "Message" ? undefined : type);
  return validate(value) ? undefined : ajv.errorsText(validate.errors, { dataVar: type });
}

/**
 * Compiles a JSON Schema that is no contract, such as the form of a result. The check returns
 * the reason why a value does not match, or undefined, and changes nothing in the value.
 */
export function checker(schema: object): (value: unknown) => string | undefined {
  const validate = ajv.compile(schema);
  return (value) => (validate(value) ? undefined : ajv.errorsText(validate.errors, { dataVar: "the result" }));
}

/** mismatch as a type guard. */
export function matches<T extends keyof SidecarTypes>(type: T, value: unknown): value is SidecarTypes[T] {
  return mismatch(type, value) === undefined;
}
