import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { checkLock, checkSelection, plan } from "./check-locked-consumer.mjs";

const sdk = "github.com/Sevyn17/tenon";
const version = "v0.8.0";
const commit = "158501325f57bf903a2ea8740aac8604a8cef71b";
const sum = "h1:IOyLk3G9d6H6hbI8A/m0OSvALScUZqIqlpi+m6KSEiY=";
const goModSum = "h1:rdHTV/vpdNypi//+F84PkeCx8D83NRZLgDAFy/et5/g=";
const args = ["--version", version, "--commit", commit, "--sum", sum, "--go-mod-sum", goModSum, "--module", "client"];
const sums = `${sdk} ${version} ${sum}\n${sdk} ${version}/go.mod ${goModSum}\n`;
const manifest = { Require: [{ Path: sdk, Version: version }] };

function checkout(context) {
  const temp = realpathSync(tmpdir());
  const root = mkdtempSync(join(temp, "tenon-lock-test-"));
  context.after(() => {
    assert.equal(dirname(root), temp);
    assert.equal(realpathSync(root), root);
    rmSync(root, { recursive: true });
  });
  const moduleDir = join(root, "client");
  mkdirSync(moduleDir);
  writeFileSync(join(moduleDir, "go.mod"), "module example.org/consumer\n");
  writeFileSync(join(moduleDir, "go.sum"), sums);
  return { root, moduleDir };
}

test("先核对原始声明与两项和，只禁止框架替换", () => {
  const pin = { version, sum, goModSum, sums };
  const replacement = { Old: { Path: "example.org/proto" }, New: { Path: "../server/proto" } };
  checkLock(pin, { ...manifest, Replace: [replacement] });
  assert.throws(() => checkLock(pin, { ...manifest, Replace: [{ ...replacement, Old: { Path: sdk } }] }), /replace/);
  assert.throws(() => checkLock(pin, { Require: [] }), /require/);
  for (const line of sums.trim().split("\n")) assert.throws(() => checkLock({ ...pin, sums: line }, manifest), /checksum/);
});

test("工作区主模块、来源缺失、版本或实际目录不符均拒绝", context => {
  const { root, moduleDir } = checkout(context);
  const pin = plan(root, [...args, "--go-only"]);
  const selected = { Path: sdk, Version: version, Dir: moduleDir, Sum: sum, GoModSum: goModSum };
  const download = { ...selected, Origin: { Hash: commit } };
  assert.equal(checkSelection(pin, download, selected), moduleDir);
  assert.throws(() => checkSelection(pin, selected, selected), /Origin.Hash/);
  assert.throws(() => checkSelection(pin, { ...download, Origin: { Hash: commit.slice(0, 12) } }, selected), /full commit/);
  for (const wrong of [{ Main: true }, { Replace: {} }, { Version: "v0.7.3" }, { Dir: root }, { Sum: goModSum }, { GoModSum: sum }]) {
    assert.throws(() => checkSelection(pin, download, { ...selected, ...wrong }));
  }
});

test("使用候选锁时仍监视正式锁和工作区，附加包不能注入测试选项", context => {
  const { root, moduleDir } = checkout(context);
  mkdirSync(join(moduleDir, "testdata", "vendor-e2e"), { recursive: true });
  writeFileSync(join(moduleDir, "candidate.mod"), "module example.org/consumer\n");
  writeFileSync(join(moduleDir, "candidate.sum"), sums);
  writeFileSync(join(moduleDir, "go.sum"), "");
  const flags = [...args, "--go-only", "--modfile", "candidate.mod"];
  assert.throws(() => plan(root, flags), /skips testdata/);
  assert.throws(() => plan(root, [...flags, "--extra-package=-run=none"]), /relative package/);
  const pin = plan(root, [...flags, "--extra-package", "./testdata/vendor-e2e"]);
  assert.deepEqual(pin.packages, ["./...", "./testdata/vendor-e2e"]);
  checkLock(pin, manifest);
  pin.unchanged();
  writeFileSync(join(moduleDir, "go.sum"), sums);
  assert.throws(pin.unchanged, /lock drift/);
  writeFileSync(join(moduleDir, "go.sum"), "");
  writeFileSync(join(root, "go.work.sum"), sums);
  assert.throws(pin.unchanged, /lock drift/);
});

test("声明协议客户端后不能跳过 Web 或复用旧依赖目录", context => {
  const { root, moduleDir } = checkout(context);
  const web = join(moduleDir, "web");
  mkdirSync(web);
  writeFileSync(join(web, "package.json"), JSON.stringify({ dependencies: { "@tenon/client": "link:../../.tenon/web" } }));
  writeFileSync(join(web, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n");
  const flags = [...args, "--web", "client/web"];
  assert.equal(plan(root, flags).web, web);
  assert.throws(() => plan(root, [...args, "--go-only"]), /declares @tenon/);
  mkdirSync(join(web, "node_modules"));
  assert.throws(() => plan(root, flags), /node_modules/);
  mkdirSync(join(root, ".tenon"));
  assert.throws(() => plan(root, flags), /pre-existing .tenon/);
});
