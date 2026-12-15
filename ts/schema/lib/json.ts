// Reads JSON with the rules that pkg/jsonint applies in Go, so both languages
// read every number and object the same way: a number beyond the float64
// range (1e400), a number whose decimal text has a fraction but which reads as
// a whole number (1.00000000000000001, 0.99999999999999999 or 1e-400), and a
// whole number outside ±(2^53-1) (9007199254740992 or 1e300) are refused.
// JSON.parse alone would hand such a number to a validator as Infinity, as an
// integer that the text does not say, or as an integer that Go and JavaScript
// round differently. parseExact also refuses duplicate object keys anywhere in
// the document.

/** Takes the place of a refused number in a value from parseMarked. */
export const inexact: unique symbol = Symbol("inexact number");

/** JSON.parse with each refused number replaced by inexact. */
export function parseMarked(text: string): unknown {
  return JSON.parse(text, (_key, value: unknown, context?: { source?: string }) =>
    typeof value === "number" && refusedNumber(value, context?.source ?? "0") ? inexact : value,
  );
}

/** JSON.parse that throws a SyntaxError on a refused number or duplicate key. */
export function parseExact(text: string): unknown {
  const value = parseMarked(text);
  assertNoDuplicateKeys(text);
  if (hasInexact(value)) {
    throw new SyntaxError("JSON number beyond the float64 range, with a fraction that reads as a whole number, or a whole number beyond ±(2^53-1)");
  }
  return value;
}

function refusedNumber(value: number, source: string): boolean {
  if (!Number.isFinite(value)) return true;
  return Number.isInteger(value) && (!wholeText(source) || !Number.isSafeInteger(value));
}

// assertNoDuplicateKeys expects text that JSON.parse already accepted.
function assertNoDuplicateKeys(text: string): void {
  let i = 0;
  const skipSpace = () => {
    while (i < text.length && /[\t\n\r ]/.test(text[i])) i++;
  };
  const readString = (): string => {
    const start = i++;
    while (i < text.length) {
      const c = text[i++];
      if (c === "\\") i++;
      else if (c === '"') return JSON.parse(text.slice(start, i)) as string;
    }
    throw new SyntaxError("unterminated string");
  };
  const readValue = (): void => {
    skipSpace();
    const c = text[i];
    if (c === "{") {
      i++;
      const keys = new Set<string>();
      skipSpace();
      if (text[i] === "}") {
        i++;
        return;
      }
      while (true) {
        skipSpace();
        const key = readString();
        if (keys.has(key)) throw new SyntaxError(`duplicate object key ${JSON.stringify(key)}`);
        keys.add(key);
        skipSpace();
        i++; // colon
        readValue();
        skipSpace();
        if (text[i] === ",") {
          i++;
          continue;
        }
        if (text[i] === "}") {
          i++;
          return;
        }
        throw new SyntaxError("invalid object");
      }
    }
    if (c === "[") {
      i++;
      skipSpace();
      if (text[i] === "]") {
        i++;
        return;
      }
      while (true) {
        readValue();
        skipSpace();
        if (text[i] === ",") {
          i++;
          continue;
        }
        if (text[i] === "]") {
          i++;
          return;
        }
        throw new SyntaxError("invalid array");
      }
    }
    if (c === '"') {
      readString();
      return;
    }
    while (i < text.length && !/[\s,\]\}:]/.test(text[i])) i++;
  };
  readValue();
}

export function hasInexact(value: unknown): boolean {
  if (value === inexact) return true;
  if (value === null || typeof value !== "object") return false;
  return Object.values(value).some(hasInexact);
}

// wholeText reports whether a JSON number literal's exact decimal value is an
// integer: the exponent covers the fraction digits that are not trailing zeros.
function wholeText(source: string): boolean {
  const [, whole = "", frac = "", exp = "0"] = /^-?(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(source) ?? [];
  const digits = whole + frac;
  const zeros = digits.length - digits.replace(/0+$/, "").length;
  return /^0*$/.test(digits) || BigInt(exp) - BigInt(frac.length - zeros) >= 0n;
}
