// 凭据不能进浏览器控制台：console.* 的参数里不得引用 token 变量、localStorage 或 document.cookie。
// 控制台内容会被浏览器扩展、录屏、错误上报工具收集；字符串里提到"token"不算，只看实际引用的值。
// 用法：node scripts/check-console-secrets.mjs [src 目录]
import fs from 'node:fs';
import path from 'node:path';
import ts from 'typescript';

const root = process.argv[2] ?? 'src';
const tokenNames = /^(token|authToken|accessToken|refreshToken|jwt|altToken|storedToken)$/;

function files(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) return files(p);
    return /\.(ts|tsx)$/.test(e.name) ? [p] : [];
  });
}

// 返回参数子树里第一个泄露凭据的引用（文本），没有则返回 null
function leak(node) {
  if (ts.isIdentifier(node) && tokenNames.test(node.text)) {
    // 对象字面量的键名（{ token: x }）不是引用；x 才是
    const p = node.parent;
    if (!(p && ts.isPropertyAssignment(p) && p.name === node)) return node.text;
  }
  if (ts.isPropertyAccessExpression(node)) {
    const text = node.getText();
    if (text === 'document.cookie' || text.startsWith('localStorage.')) return text;
  }
  if (ts.isIdentifier(node) && node.text === 'localStorage' && !ts.isPropertyAccessExpression(node.parent)) return 'localStorage';
  return ts.forEachChild(node, leak) ?? null;
}

const problems = [];
for (const file of files(root)) {
  const source = ts.createSourceFile(file, fs.readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true);
  const visit = (node) => {
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.expression.getText() === 'console'
    ) {
      for (const arg of node.arguments) {
        const found = leak(arg);
        if (found) {
          const { line } = source.getLineAndCharacterOfPosition(node.getStart());
          problems.push(`${file}:${line + 1}: console.${node.expression.name.text} 输出了 ${found}`);
          break;
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

if (problems.length) {
  console.error(problems.join('\n'));
  process.exit(1);
}
