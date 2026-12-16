// Builds the sidecar as a Node single executable for this platform, see
// docs/adr/0004. Writes to sidecar/dist/:
// - sidecar.cjs, the bundle, which also runs on plain Node 24 with the options in main.ts;
// - constellation-sidecar, the Node binary that runs this script with the
//   bundle in it.
import { execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { VERSION as piVersion } from "@earendil-works/pi-coding-agent";
import { build } from "esbuild";
import postject from "postject";

const root = fileURLToPath(new URL("../../", import.meta.url));
const dist = `${root}sidecar/dist`;

// The executable holds this Node, so it must be the pinned one.
const pinned = /^node = "(.+)"$/m.exec(readFileSync(`${root}mise.toml`, "utf8"))?.[1];
if (process.versions.node !== pinned) throw new Error(`Node ${process.versions.node} runs this build, mise.toml pins ${pinned}; run: mise install`);
// On macOS the copy needs a new signature, and Windows needs another file name.
if (process.platform !== "linux") throw new Error(`no single executable for ${process.platform} yet; use node --disable-sigusr1 --no-global-search-paths sidecar.cjs with Node 24`);

rmSync(dist, { recursive: true, force: true });
mkdirSync(dist, { recursive: true });

// The library that shrinks the images of the read tool loads a WebAssembly file from beside
// its script. When that is not there, pi takes one from the current directory: the checkout,
// where the agent can write, so its code would run beside the model keys. So the bundle
// itself has the file, and nothing looks for it.
const imageLibrary = {
  name: "image-library",
  setup(bundler) {
    bundler.onLoad({ filter: /[\\/]photon-node[\\/]photon_rs\.js$/ }, ({ path }) => {
      const read = "const bytes = require('fs').readFileSync(path);";
      const [before, after, ...more] = readFileSync(path, "utf8").split(read);
      if (after === undefined || more.length > 0) throw new Error(`${path} no longer reads its WebAssembly file as this build expects`);
      return { contents: `${before}const bytes = require("./photon_rs_bg.wasm");${after}`, loader: "js" };
    });
  },
};

const { metafile } = await build({
  entryPoints: [`${root}sidecar/src/main.ts`],
  outfile: `${dist}/sidecar.cjs`,
  bundle: true,
  platform: "node",
  target: "node24",
  format: "cjs",
  // A CommonJS bundle has no import.meta.url, which pi needs.
  banner: { js: 'const importMetaUrl = require("node:url").pathToFileURL(__filename).href;' },
  define: { "import.meta.url": "importMetaUrl", __PI_VERSION__: JSON.stringify(piVersion) },
  legalComments: "external",
  loader: { ".wasm": "binary" },
  plugins: [imageLibrary],
  metafile: true,
  logLevel: "warning",
});
if (!Object.keys(metafile.inputs).some((file) => file.endsWith("/photon_rs_bg.wasm"))) throw new Error("the bundle has no photon_rs_bg.wasm");

const blob = `${dist}/sea.blob`;
const config = `${dist}/sea.json`;
writeFileSync(
  config,
  JSON.stringify({
    main: `${dist}/sidecar.cjs`,
    output: blob,
    disableExperimentalSEAWarning: true,
    useCodeCache: true,
    // The executable takes no Node options from its command line, see main.ts.
    execArgv: ["--disable-sigusr1", "--no-global-search-paths"],
  }),
);
execFileSync(process.execPath, ["--experimental-sea-config", config], { stdio: "inherit" });

const executable = `${dist}/constellation-sidecar`;
copyFileSync(process.execPath, executable);
// Readable, so that it can be copied. It takes model keys only where it is
// installed with a mode that its user cannot read, see the design doc.
chmodSync(executable, 0o755);
// The fuse is Node's fixed marker for "this binary has an application".
await postject.inject(executable, "NODE_SEA_BLOB", readFileSync(blob), { sentinelFuse: "NODE_SEA_FUSE_fce680ab2cc467b6e072b8b5df1996b2" });
