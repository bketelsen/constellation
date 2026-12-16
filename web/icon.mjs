// Draws icon.svg as a PNG, because a phone takes no SVG for its home screen, and the repository
// holds no binaries. It knows just the forms that icon.svg has: a background, one closed line and
// circles. Anything else is an error, so the two icons stay the same.
import { crc32, deflateSync } from "node:zlib";

/** How much of a pixel is inside, for the distance to the edge in pixels. */
const inside = (distance) => Math.min(1, Math.max(0, 0.5 - distance));

const color = (hex) => {
  const long = hex.length === 4 ? [...hex.slice(1)].map((c) => c + c).join("") : hex.slice(1);
  return [0, 2, 4].map((at) => parseInt(long.slice(at, at + 2), 16));
};

export function png(svg, size) {
  const form = /^<svg xmlns="[^"]+" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="(#\w+)"\/><g stroke="(#\w+)" stroke-width="([\d.]+)"><path d="M(\d+) (\d+) (\d+) (\d+)l(\d+) (\d+)-(\d+) (\d+)z" fill="none"\/><\/g><g fill="(#\w+)">((?:<circle cx="[\d.]+" cy="[\d.]+" r="[\d.]+"\/>)+)<\/g><\/svg>\s*$/.exec(svg);
  if (!form) throw new Error("web/icon.mjs does not know a form in icon.svg");
  const [, back, line, width, ...rest] = form;
  const [x1, y1, x2, y2, dx, dy, mx, ey] = rest.slice(0, 8).map(Number);
  const corners = [[x1, y1], [x2, y2], [x2 + dx, y2 + dy], [x2 + dx - mx, y2 + dy + ey]];
  const circles = [...rest[9].matchAll(/cx="([\d.]+)" cy="([\d.]+)" r="([\d.]+)"/g)].map((m) => m.slice(1).map(Number));
  const colors = { back: color(back), line: color(line), dot: color(rest[8]) };
  const scale = size / 32;

  const rows = Buffer.alloc(size * (1 + size * 3)); // each row starts with its filter, none
  for (let py = 0; py < size; py++) {
    for (let px = 0; px < size; px++) {
      const [x, y] = [(px + 0.5) / scale, (py + 0.5) / scale];
      const toLine = Math.min(...corners.map(([ax, ay], i) => {
        const [bx, by] = corners[(i + 1) % corners.length];
        const along = Math.min(1, Math.max(0, ((x - ax) * (bx - ax) + (y - ay) * (by - ay)) / ((bx - ax) ** 2 + (by - ay) ** 2)));
        return Math.hypot(x - ax - along * (bx - ax), y - ay - along * (by - ay));
      })) - Number(width) / 2;
      const toDot = Math.min(...circles.map(([cx, cy, r]) => Math.hypot(x - cx, y - cy) - r));
      for (let c = 0; c < 3; c++) {
        let value = colors.back[c];
        value += (colors.line[c] - value) * inside(toLine * scale);
        value += (colors.dot[c] - value) * inside(toDot * scale);
        rows[py * (1 + size * 3) + 1 + px * 3 + c] = Math.round(value);
      }
    }
  }

  const chunk = (name, data) => {
    const body = Buffer.concat([Buffer.from(name), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc32(body), body.length + 4);
    return out;
  };
  const head = Buffer.alloc(13);
  head.writeUInt32BE(size, 0);
  head.writeUInt32BE(size, 4);
  head.set([8, 2], 8); // 8 bits for each of red, green and blue
  return Buffer.concat([Buffer.from("\x89PNG\r\n\x1a\n", "latin1"), chunk("IHDR", head), chunk("IDAT", deflateSync(rows, { level: 9 })), chunk("IEND", Buffer.alloc(0))]);
}
