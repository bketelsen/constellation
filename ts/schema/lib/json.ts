// Reads JSON with the number rule that pkg/jsonint applies in Go, so both
// languages read every number the same way: a number beyond the float64
// range (1e400), and a number whose decimal text has a fraction but which
// reads as a whole number (1.00000000000000001, 0.99999999999999999 or
// 1e-400), are refused. JSON.parse alone would hand such a number to a
// validator as Infinity, or as an integer that the text does not say.

/** Takes the place of a refused number in a value from parseMarked. */
export const inexact: unique symbol = Symbol("inexact number");

/** JSON.parse with each refused number replaced by inexact. */
export function parseMarked(text: string): unknown {
  return JSON.parse(text, (_key, value: unknown, context?: { source?: string }) =>
    typeof value === "number" && (!Number.isFinite(value) || (Number.isInteger(value) && !wholeText(context?.source ?? "0")))
      ? inexact
      : value,
  );
}

/** JSON.parse that throws a SyntaxError on a refused number. */
export function parseExact(text: string): unknown {
  const value = parseMarked(text);
  if (hasInexact(value)) throw new SyntaxError("JSON number beyond the float64 range, or with a fraction that reads as a whole number");
  return value;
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
