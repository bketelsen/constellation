// Validates schema/testdata/*.json against the schemas with Ajv, the
// validator a TypeScript producer would use. The Go test runs the same
// fixtures.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { Ajv2020 } from "ajv/dist/2020.js";
import addFormats from "ajv-formats";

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

const files = readdirSync(join(schemaDir, "testdata")).filter((f) => f.endsWith(".json"));
assert.ok(files.length > 0, "no fixtures");

for (const file of files) {
  const name = file.replace(/\.json$/, "");
  const set = JSON.parse(readFileSync(join(schemaDir, "testdata", file), "utf8")) as {
    valid: Fixture[];
    invalid: Fixture[];
  };
  const validator = (def?: string) => {
    const ref = `${base}${name}.schema.json${def ? `#/$defs/${def}` : ""}`;
    const validate = ajv.getSchema(ref);
    assert.ok(validate, `no schema ${ref}`);
    return validate;
  };
  for (const f of set.valid) {
    test(`${name}/valid/${f.name}`, () => {
      const validate = validator(f.def);
      assert.ok(validate(f.value), ajv.errorsText(validate.errors));
    });
  }
  for (const f of set.invalid) {
    test(`${name}/invalid/${f.name}`, () => {
      assert.equal(validator(f.def)(f.value), false, "accepted");
    });
  }
}
