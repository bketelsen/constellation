// Each text can be read: 4.5 to 1 against what is behind it, as WCAG asks for.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const css = readFileSync(new URL("../src/app.css", import.meta.url), "utf8");

function light(hex: string): number {
  const long = hex.length === 4 ? [...hex.slice(1)].map((c) => c + c).join("") : hex.slice(1);
  const [r, g, b] = [0, 2, 4].map((at) => {
    const part = parseInt(long.slice(at, at + 2), 16) / 255;
    return part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

test("the colors have enough contrast", () => {
  const colors = new Map([...css.matchAll(/--(\w+): light-dark\((#\w+), (#\w+)\)/g)].map(([, name, ...both]) => [name!, both.map(light)]));
  for (const text of ["text", "quiet", "link", "owner", "good"]) {
    const changes = ["text", "quiet"].includes(text) ? ["added", "removed"] : []; // in a difference
    for (const back of ["back", "card", ...changes]) { // a button has the color of a text behind it, and "back" as its text
      for (const mode of [0, 1]) {
        const [a, b] = [colors.get(text)![mode]!, colors.get(back)![mode]!];
        const ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
        assert.ok(ratio >= 4.5, `${text} on ${back}, ${mode ? "dark" : "light"}: ${ratio.toFixed(2)}`);
      }
    }
  }
  assert.doesNotMatch(css, /opacity/, "it takes contrast away");
});
