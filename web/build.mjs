// Builds the web app into internal/hub/webapp/dist, which hubd takes in at its own build.
import { copyFileSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";
import { png } from "./icon.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
const dist = `${root}internal/hub/webapp/dist`;

for (const name of readdirSync(dist)) if (name !== ".gitignore") rmSync(`${dist}/${name}`, { recursive: true });

await build({
  entryPoints: [`${root}web/src/app.tsx`, `${root}web/src/app.css`, `${root}web/src/sw.ts`],
  outdir: dist,
  bundle: true,
  minify: true,
  format: "esm",
  target: ["chrome123", "firefox121", "safari17.5"], // light-dark() in CSS
  jsx: "automatic",
  jsxImportSource: "preact",
  legalComments: "eof",
  logLevel: "warning",
});
copyFileSync(`${root}web/src/index.html`, `${dist}/index.html`);
copyFileSync(`${root}web/src/icon.svg`, `${dist}/icon.svg`);
copyFileSync(`${root}web/src/manifest.webmanifest`, `${dist}/manifest.webmanifest`);
writeFileSync(`${dist}/icon.png`, png(readFileSync(`${root}web/src/icon.svg`, "utf8"), 512));
