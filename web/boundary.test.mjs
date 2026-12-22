import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { expect, it } from "vitest";

const root = fileURLToPath(new URL("./src/", import.meta.url));
const files = new Set(ts.sys.readDirectory(root, [".ts"]).map((file) => resolve(file)));

function checkSource(file, text) {
  const test = file.endsWith(".test.ts");
  const issues = [];
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest);

  function checkImport(node) {
    if (!node || !ts.isStringLiteralLike(node)) {
      issues.push("non-literal import");
      return;
    }
    const spec = node.text;
    if (test && spec === "vitest") return;
    const target = resolve(dirname(file), spec.replace(/\.[jt]s$/, "") + ".ts");
    if (!/^\.{1,2}\//.test(spec) || !files.has(target) || target.endsWith(".test.ts")) issues.push(spec);
  }

  function visit(node) {
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      if (node.moduleSpecifier) checkImport(node.moduleSpecifier);
    } else if (ts.isExternalModuleReference(node)) {
      checkImport(node.expression);
    } else if (ts.isImportTypeNode(node)) {
      checkImport(node.argument.literal);
    } else if (ts.isCallExpression(node)) {
      const dynamic = node.expression.kind === ts.SyntaxKind.ImportKeyword;
      const required = ts.isIdentifier(node.expression) && node.expression.text === "require";
      const [argument] = node.arguments;
      const wails = dynamic && file === resolve(root, "transport.ts") && argument && ts.isIdentifier(argument) && argument.text === "runtime";
      if ((dynamic || required) && !wails) checkImport(argument);
    }
    if (!test && (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) && /\p{Script=Han}/u.test(node.text)) {
      issues.push(node.text);
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  return issues;
}

it("协议源码只引用自身，不携带界面文案；测试可额外使用 vitest", () => {
  expect(files.has(resolve(root, "index.ts"))).toBe(true);
  for (const file of files) expect(checkSource(file, ts.sys.readFile(file)), file).toEqual([]);
});

it("区分导入、示例字符串和注释，子目录只可引用客户端内的源码", () => {
  const file = resolve(root, "nested/client.ts");
  const sample = [
    'export * from "../wire.gen";',
    'const sample = \'import("react")\';',
    '// import "react";',
    'import "vitest";',
    'export * from "../../shell";',
    'import("react");',
    'require("../sessions.test");',
  ];
  expect(checkSource(file, sample.join("\n"))).toEqual(["vitest", "../../shell", "react", "../sessions.test"]);
});
