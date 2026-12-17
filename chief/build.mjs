// Builds dist/chief.tar.gz, what a release has for the service of the chief: its programs, the documentation, and the names of the packages
// from npm that it needs. The Agent SDK is not in it, because its license does not allow that (ADR-0035). The service gets it at its start.
import { execFileSync } from "node:child_process";
import { cpSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";

const root = fileURLToPath(new URL("../", import.meta.url));
const out = `${root}chief/dist/chief`;
const ours = "@constellation/schema"; // goes into the programs

rmSync(`${root}chief/dist`, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
const { dependencies } = JSON.parse(readFileSync(`${root}chief/package.json`, "utf8"));
delete dependencies[ours];
await build({
  entryPoints: [`${root}chief/src/main.ts`, `${root}chief/src/sign-in.ts`],
  outdir: out,
  outExtension: { ".js": ".mjs" },
  bundle: true,
  platform: "node",
  target: "node24",
  format: "esm",
  external: Object.keys(dependencies),
  logLevel: "warning",
});

// The part of our own lock file that these packages need, so that npm installs exactly what was tested.
const { packages } = JSON.parse(readFileSync(`${root}package-lock.json`, "utf8"));
const found = {};
function take(name, from, optional) {
  for (let at = from; ; at = at.slice(0, Math.max(0, at.lastIndexOf("node_modules/") - 1))) {
    const path = `${at ? `${at}/` : ""}node_modules/${name}`;
    if (packages[path]) {
      if (found[path]) return;
      const { dev: _, ...entry } = packages[path];
      found[path] = entry;
      for (const n of Object.keys({ ...entry.dependencies, ...entry.peerDependencies })) take(n, path, entry.peerDependenciesMeta?.[n]?.optional);
      for (const n of Object.keys(entry.optionalDependencies ?? {})) take(n, path, true);
      return;
    }
    if (!at) break;
  }
  if (!optional) throw new Error(`package-lock.json does not have ${name}, which ${from || "the chief"} needs`);
}
for (const name of Object.keys(dependencies)) take(name, "", false);
const about = { name: "constellation-chief", version: "0.0.0", private: true, type: "module", dependencies };
const write = (name, value) => writeFileSync(`${out}/${name}`, `${JSON.stringify(value, null, 2)}\n`);
write("package.json", about);
write("package-lock.json", { name: about.name, version: about.version, lockfileVersion: 3, requires: true, packages: { "": about, ...Object.fromEntries(Object.entries(found).sort(([a], [b]) => (a < b ? -1 : 1))) } });

for (const name of ["README.md", "adr", "design", "specs", "plans"]) cpSync(`${root}docs/${name}`, `${out}/docs/${name}`, { recursive: true });
// The same files make the same archive.
const tar = execFileSync("tar", ["--sort=name", "--owner=0", "--group=0", "--numeric-owner", "--mtime=@0", "--mode=u=rwX,go=rX", "-C", out, "-cf", "-", "."], { maxBuffer: 1 << 28 });
writeFileSync(`${root}chief/dist/chief.tar.gz`, gzipSync(tar));
