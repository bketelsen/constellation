// Validates schema/testdata/*.json against the schemas with Ajv, the
// validator a TypeScript producer would use, after reading them with the
// number rule of lib/json.ts. The Go test runs the same fixtures, and the
// differential test below runs one input list through both languages.
import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Ajv2020 } from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import { hasInexact, parseExact, parseMarked } from "../lib/json.ts";

const schemaDir = join(import.meta.dirname, "../../../schema");
const base = "https://github.com/bketelsen/constellation/schema/";

interface Fixture {
  name: string;
  def?: string;
  value: unknown;
}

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
for (const file of readdirSync(schemaDir).filter((f) => f.endsWith(".schema.json"))) {
  ajv.addSchema(JSON.parse(readFileSync(join(schemaDir, file), "utf8")));
}

function validator(name: string, def?: string) {
  const ref = `${base}${name}.schema.json${def ? `#/$defs/${def}` : ""}`;
  const validate = ajv.getSchema(ref);
  assert.ok(validate, `no schema ${ref}`);
  return validate;
}

const files = readdirSync(join(schemaDir, "testdata")).filter((f) => f.endsWith(".json"));
assert.ok(files.length > 0, "no fixtures");

for (const file of files) {
  const name = file.replace(/\.json$/, "");
  const set = parseMarked(readFileSync(join(schemaDir, "testdata", file), "utf8")) as {
    valid: Fixture[];
    invalid: Fixture[];
  };
  for (const f of set.valid) {
    test(`${name}/valid/${f.name}`, () => {
      assert.ok(!hasInexact(f.value), "a number the number rule refuses");
      const validate = validator(name, f.def);
      assert.ok(validate(f.value), ajv.errorsText(validate.errors));
    });
  }
  for (const f of set.invalid) {
    test(`${name}/invalid/${f.name}`, () => {
      assert.ok(hasInexact(f.value) || !validator(name, f.def)(f.value), "accepted");
    });
  }
}

// TestVerdicts in schema/schema_test.go writes every fixture, and every valid
// fixture with each number replaced by each of a list of literals, with the
// Go verdict (reader, schema and Go types). TypeScript must agree on each.
test("Go and TypeScript give the same verdict on each input", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "verdicts-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const out = join(dir, "verdicts.json");
  execFileSync("go", ["test", "-count=1", "-run", "^TestVerdicts$", "./schema"], {
    cwd: join(schemaDir, ".."),
    env: { ...process.env, SCHEMA_VERDICTS: out },
    stdio: "pipe",
  });
  const inputs = JSON.parse(readFileSync(out, "utf8")) as { name: string; schema: string; def?: string; text: string; accept: boolean }[];
  const differ = inputs.filter((input) => {
    let value: unknown;
    try {
      value = parseExact(input.text);
    } catch {
      return input.accept;
    }
    return validator(input.schema, input.def)(value) !== input.accept;
  });
  t.diagnostic(`${inputs.length} inputs, ${inputs.filter((i) => i.accept).length} accepted by Go, ${differ.length} verdicts differ`);
  assert.ok(inputs.length > 1000, `only ${inputs.length} inputs`);
  assert.deepEqual(differ.map((i) => `${i.name} (Go ${i.accept ? "accepts" : "rejects"}): ${i.text}`), []);
});
