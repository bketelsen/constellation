// Text helpers for events and tool output.

/** The text of a message's or tool result's content blocks; other blocks appear as [type]. */
export function textOf(content: unknown): string {
  if (!Array.isArray(content)) return "";
  return content.map((block) => (block?.type === "text" ? String(block.text ?? "") : `[${block?.type}]`)).join("");
}

/** Cuts text to max UTF-16 units, never between the halves of a surrogate pair. */
export function clip(text: string, max: number): string {
  if (text.length <= max) return text;
  const end = /[\uD800-\uDBFF]/.test(text[max - 1]!) ? max - 1 : max;
  return `${text.slice(0, end)}… [${text.length - end} more chars]`;
}
