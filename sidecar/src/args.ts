// Makes the arguments of a tool call fit for the wire. They come from the
// model and can hold what the runner refuses to read (ts/schema/lib/json.ts),
// which would end the session: so no argument goes out unchecked.

/** JSON.stringify runs out of stack at a few thousand levels; no tool needs this many. */
const maxDepth = 500;

/**
 * Returns a copy of args that the runner can read, and why it cannot read args
 * themselves: undefined when it can. The copy is for display only. It has
 * each refused number as text.
 */
export function sendable(args: unknown): { copy: unknown; problem: string | undefined } {
  let problem: string | undefined;
  const copy = (value: unknown, name: string, depth: number): unknown => {
    if (typeof value === "number" && !(Number.isInteger(value) ? Number.isSafeInteger(value) : Number.isFinite(value))) {
      problem ??= `${name} is ${value}, and a number must be finite, and within ±(2^53-1) if it is whole`;
      return String(value);
    }
    if (value === null || typeof value !== "object") return value;
    if (depth > maxDepth) {
      problem ??= `they are nested deeper than ${maxDepth} levels`;
      return "…";
    }
    if (Array.isArray(value)) return value.map((item) => copy(item, name, depth + 1));
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => {
        // Go reads each lone surrogate as U+FFFD, so two such keys become one.
        if (!key.isWellFormed()) problem ??= `the key ${JSON.stringify(key)} is not valid Unicode`;
        return [key.toWellFormed(), copy(item, key, depth + 1)];
      }),
    );
  };
  return { copy: copy(args, "the value", 1), problem };
}
