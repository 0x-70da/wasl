// Dual ESM + CJS build with plain tsc (no bundler dependency).
// dist/esm/*.js + .d.ts, dist/cjs/*.js, each with a package.json type marker.
import { execFileSync } from "node:child_process";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const tsc = join(root, "node_modules", "typescript", "bin", "tsc");

rmSync(join(root, "dist"), { recursive: true, force: true });

const common = [
  "--project",
  join(root, "tsconfig.json"),
  "--declaration",
  "--declarationMap",
  "--sourceMap",
];

execFileSync(
  process.execPath,
  [
    tsc,
    ...common,
    "--module",
    "NodeNext",
    "--moduleResolution",
    "NodeNext",
    "--outDir",
    join(root, "dist", "esm"),
  ],
  { stdio: "inherit" },
);
execFileSync(
  process.execPath,
  [
    tsc,
    ...common,
    "--module",
    "CommonJS",
    "--moduleResolution",
    "Node10",
    "--declaration",
    "false",
    "--declarationMap",
    "false",
    "--outDir",
    join(root, "dist", "cjs"),
  ],
  { stdio: "inherit" },
);

for (const [dir, type] of [
  ["esm", "module"],
  ["cjs", "commonjs"],
]) {
  mkdirSync(join(root, "dist", dir), { recursive: true });
  writeFileSync(join(root, "dist", dir, "package.json"), `${JSON.stringify({ type }, null, 2)}\n`);
}
console.log("built dist/esm + dist/cjs");
