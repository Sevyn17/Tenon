import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { lstatSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, symlinkSync, unlinkSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const sdk = "github.com/Sevyn17/tenon";
const client = "@tenon/client";
const stat = path => lstatSync(path, { throwIfNoEntry: false });

export function plan(root, args) {
  const string = { type: "string" };
  const { values } = parseArgs({ args, options: {
    module: string, modfile: string, version: string, commit: string, sum: string, "go-mod-sum": string,
    web: string, "pnpm-version": string, "go-only": { type: "boolean" }, "extra-package": { type: "string", multiple: true },
  } });
  const { version, commit, sum, "go-mod-sum": goModSum, modfile = "go.mod" } = values;
  assert.match(version, /^v\d+\.\d+\.\d+(?:-[\w.-]+)?$/, "expected --version");
  assert.match(commit, /^[a-f0-9]{40}$/, "expected full --commit");
  for (const [name, hash] of [["--sum", sum], ["--go-mod-sum", goModSum]]) {
    assert.match(hash, /^h1:[A-Za-z0-9+/]{43}=$/, `expected ${name}`);
  }
  assert.match(modfile, /^[\w-]+\.mod$/, "--modfile must be a local .mod filename");
  assert.notEqual(!!values.web, !!values["go-only"], "choose --web <dir> or --go-only");
  const inside = name => {
    const path = resolve(root, name);
    assert(path === root || path.startsWith(root + sep), "directory outside checkout");
    assert.equal(realpathSync(path), path, "refusing a linked checkout subdirectory");
    return path;
  };
  const moduleDir = inside(values.module ?? ".");
  const web = values.web && inside(values.web);
  const packages = ["./..."];
  for (const extra of values["extra-package"] ?? []) {
    assert.match(extra, /^\.\/[\w-]+(?:\/[\w-]+)*$/, "expected a relative package such as ./testdata/vendor-e2e");
    packages.push(extra);
  }
  if (stat(join(moduleDir, "testdata", "vendor-e2e"))) {
    assert(packages.includes("./testdata/vendor-e2e"), "include --extra-package ./testdata/vendor-e2e; ./... skips testdata");
  }
  const link = join(root, ".tenon");
  for (const dir of new Set([root, moduleDir, web].filter(Boolean))) {
    assert(!stat(join(dir, ".tenon")), `pre-existing .tenon in ${dir}`);
    if (web) assert(!stat(join(dir, "node_modules")), `pre-existing node_modules in ${dir}`);
  }
  for (const dir of new Set([root, moduleDir, join(root, "web"), join(moduleDir, "web"), web].filter(Boolean))) {
    const path = join(dir, "package.json");
    if (dir !== web && !stat(path)) continue;
    const manifest = JSON.parse(readFileSync(path, "utf8"));
    const spec = manifest.dependencies?.[client] ?? manifest.devDependencies?.[client];
    if (dir === web) {
      assert(spec?.startsWith("link:") && resolve(web, spec.slice(5)) === join(link, "web"), "expected link to checkout .tenon/web");
    } else {
      assert(!spec, `${path} declares ${client}; verify this app with --web`);
    }
  }
  const files = new Set([join(moduleDir, "go.mod"), join(moduleDir, "go.sum"), join(moduleDir, modfile)]);
  const sumfile = join(moduleDir, modfile.replace(/\.mod$/, ".sum"));
  files.add(sumfile);
  if (web) for (const file of ["package.json", "pnpm-lock.yaml"]) files.add(join(web, file));
  const before = new Map();
  for (const path of files) {
    assert(stat(path)?.isFile(), `missing or linked lock file: ${path}`);
    before.set(path, readFileSync(path, "utf8"));
  }
  for (const file of ["go.work", "go.work.sum"]) {
    const path = join(root, file);
    before.set(path, stat(path) && readFileSync(path, "utf8"));
  }
  const unchanged = () => {
    for (const [path, contents] of before) {
      const entry = stat(path);
      assert(contents === undefined ? !entry : entry?.isFile() && readFileSync(path, "utf8") === contents, `lock drift: ${path}`);
    }
  };
  return { moduleDir, modfile, web, link, packages, version, commit, sum, goModSum, sums: before.get(sumfile),
    pnpmVersion: values["pnpm-version"] ?? "9.15.9", unchanged };
}

export function checkLock(pin, manifest) {
  assert(!manifest.Replace?.some(item => item.Old.Path === sdk || item.New.Path === sdk), "Tenon replace is not a locked consumer");
  assert.equal(manifest.Require?.find(item => item.Path === sdk)?.Version, pin.version, "Tenon require differs from expected version");
  const lines = new Set(pin.sums.split(/\r?\n/));
  assert(lines.has(`${sdk} ${pin.version} ${pin.sum}`), "missing original Tenon module checksum");
  assert(lines.has(`${sdk} ${pin.version}/go.mod ${pin.goModSum}`), "missing original Tenon go.mod checksum");
}

export function checkSelection(pin, download, selected) {
  assert(download.Origin?.Hash, "module proxy omitted Origin.Hash; retry with a verified source that reports the full commit");
  assert.equal(download.Origin?.Hash, pin.commit, "download must report the expected full commit");
  for (const dep of [download, selected]) {
    assert.equal(dep.Path, sdk);
    assert(!dep.Main && !dep.Replace, "workspace or replacement selected");
    assert.equal(dep.Version, pin.version);
    assert.equal(dep.Sum, pin.sum);
    assert.equal(dep.GoModSum, pin.goModSum);
    if (dep.Origin?.Hash) assert.equal(dep.Origin.Hash, pin.commit);
  }
  const dir = realpathSync(download.Dir);
  assert.equal(realpathSync(selected.Dir), dir, "Go selected a different SDK directory");
  return dir;
}

function checkWeb(pin, dir, run) {
  const windows = process.platform === "win32";
  const pnpm = (...args) => windows ? run(pin.web, "cmd.exe", ["/d", "/c", "pnpm", ...args], args[0] === "--version")
    : run(pin.web, "pnpm", args, args[0] === "--version");
  symlinkSync(dir, pin.link, windows ? "junction" : "dir");
  try {
    const installed = pnpm("--version").trim();
    assert.equal(installed, pin.pnpmVersion, "pnpm version differs from --pnpm-version");
    pnpm("install", "--frozen-lockfile", "--ignore-scripts", "--package-import-method=copy", "--config.enableGlobalVirtualStore=false");
    const entry = realpathSync(createRequire(join(pin.web, "package.json")).resolve(client));
    assert.equal(entry, realpathSync(join(dir, "web", "src", "index.ts")), "Web SDK source differs from Go");
    console.log(client, entry);
    for (const task of ["typecheck", "test", "build"]) pnpm("run", task);
  } finally {
    assert(stat(pin.link)?.isSymbolicLink() && realpathSync(pin.link) === dir, "temporary SDK link changed; refusing to remove it");
    unlinkSync(pin.link);
  }
}

function verify(pin, scratch) {
  const inherited = { ...process.env };
  for (const name of Object.keys(inherited)) {
    if (/^(MORTISE_|TENON_|STRESS$|GIT_CONFIG_|GO[A-Z0-9_]+$|CGO_ENABLED$|HOME$)/i.test(name)) delete inherited[name];
  }
  const env = { ...inherited, CI: "true", GIT_TERMINAL_PROMPT: "0", GOENV: "off", GOWORK: "off", GOTOOLCHAIN: "local",
    GOFLAGS: "-mod=readonly -modcacherw" + (pin.modfile === "go.mod" ? "" : ` -modfile=${pin.modfile}`),
    GOMODCACHE: join(scratch, "modules"), GOPATH: join(scratch, "gopath"),
    GOPROXY: process.env.GOPROXY ?? "https://proxy.golang.org,direct", GOSUMDB: process.env.GOSUMDB ?? "sum.golang.org",
    HOME: join(scratch, "home"), MORTISE_HOME: join(scratch, "mortise"), TENON_HOME: join(scratch, "tenon") };
  assert(env.GOSUMDB && env.GOSUMDB !== "off", "Go checksum verification must be enabled");
  for (const dir of [env.HOME, env.MORTISE_HOME, env.TENON_HOME]) mkdirSync(dir);
  function run(cwd, cmd, args, capture = false) {
    console.log(">", cmd, ...args);
    return execFileSync(cmd, args, { cwd, env, windowsHide: true, encoding: "utf8", maxBuffer: 16 * 1024 * 1024,
      stdio: ["ignore", capture ? "pipe" : "inherit", "inherit"] });
  }
  const go = (...args) => run(pin.moduleDir, "go", args);
  const readGo = (...args) => run(pin.moduleDir, "go", args, true);
  go("version");
  checkLock(pin, JSON.parse(readGo("mod", "edit", "-json")));
  const download = JSON.parse(readGo("mod", "download", "-json", `${sdk}@${pin.version}`));
  const selected = JSON.parse(readGo("list", "-mod=readonly", "-m", "-json", sdk));
  const dir = checkSelection(pin, download, selected);
  console.log(sdk, pin.version, pin.commit, pin.sum, pin.goModSum, dir);
  if (pin.web) checkWeb(pin, dir, run);
  const imports = readGo("list", "-mod=readonly", "-deps", "-test", "-f", `{{if .Module}}{{if eq .Module.Path "${sdk}"}}{{.ImportPath}}{{end}}{{end}}`, ...pin.packages);
  assert(imports.trim(), "test dependency graph does not use Tenon");
  go("mod", "verify");
  pin.unchanged();
  go("test", "-mod=readonly", "-count=1", "-p=2", ...pin.packages);
  go("mod", "verify");
}

if (process.argv[1] && realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const pin = plan(realpathSync(process.cwd()), process.argv.slice(2));
  const temp = realpathSync(tmpdir());
  const scratch = mkdtempSync(join(temp, "tenon-consumer-"));
  try {
    verify(pin, scratch);
  } finally {
    assert.equal(dirname(scratch), temp);
    assert.equal(realpathSync(scratch), scratch);
    rmSync(scratch, { recursive: true, maxRetries: 3 });
    pin.unchanged();
  }
  console.log("Locked consumer passed:", pin.version, pin.modfile, pin.web ? "Go + Web" : "Go only");
}
