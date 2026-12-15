# 0005 — Refuse duplicate object members and out-of-range whole numbers on the wire

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

The schema contracts share wire input between Go and TypeScript readers. JSON
allows a parser to keep the last value of a repeated object key without error,
so Go and JavaScript can both silently drop an earlier member that a schema
validator or another parser saw. JSON Schema also cannot see duplicate keys.

Numbers inside free-form JSON values such as tool `args`, a hook's `subject`
and `patch`, an error's `data`, a UI block and workflow answers have no schema
field to bound them. Go and JavaScript both hold whole numbers up to 2^53-1
exactly, but round larger whole numbers differently and turn `1e300` into an
approximate float64. The existing number rule already applies everywhere in a
document, but the integer range applied only to typed integer fields.

TypeScript had no wire reader when the first schema slice landed. The reader
that follows must parse with `ts/schema/lib/json.ts` and validate with Ajv in
one place, as `schema/README.md` requires.

## Decision

A reader refuses a JSON document that repeats an object key at any depth,
including two escaped spellings that decode to the same name. Separate objects
may use the same key. Go applies the rule in `pkg/jsonint`, which `pkg/wire`
and the generated types call; TypeScript applies it in `parseExact` of
`ts/schema/lib/json.ts`.

Every number whose exact decimal value is a whole number must lie within
±(2^53-1), wherever it appears, including free-form JSON values. Readers
refuse a whole number outside that range, a number beyond the float64 range,
and a number whose text has a fraction but whose float64 value is whole.
Fractions such as `0.1` and `1e-5` remain valid when finite.

The TypeScript wire reader parses with `parseExact`, which enforces the number
and duplicate-key rules, and validates the result against the schema with Ajv
in one place. It never validates the result of a plain `JSON.parse`.

## Consequences

- A schema-valid document with a repeated key is refused, so the parsed value
  never depends on the order of duplicate members.
- A whole number above 2^53-1 in a free-form value is refused instead of being
  rounded; producers must encode such identifiers as JSON strings.
- The schema `number` type still accepts a fractional value within float64, but
  a whole value such as `1e300` is refused by the reader rule even where no
  range bounds the field.
- Both languages apply one rule set, and the differential test covers it.

## Alternatives considered

- **Keep the last duplicate key:** rejected because parsers and validators can
  disagree and an earlier member disappears silently.
- **Bound integers only where a schema declares an integer:** rejected because
  free-form values would still lose precision between Go and TypeScript.
- **Leave the TypeScript reader to plain `JSON.parse`:** rejected because it
  cannot see duplicate keys or the number text, and would disagree with Go.

## References

- Shapes: [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md)
