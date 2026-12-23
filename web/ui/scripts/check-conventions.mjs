// 前端约定检查（基于 TypeScript AST），由 make web-check 运行。用法：node scripts/check-conventions.mjs [src 目录]
//
// 1. 凭据不能进浏览器控制台：console.* 的参数里不得引用 token 变量、localStorage 或 document.cookie。
//    控制台内容会被浏览器扩展、录屏、错误上报工具收集；字符串里提到"token"不算，只看实际引用的值。
// 2. 流 URL "/streams/[netease/]<id>/..." 只由 src/utils/stream.ts 拼接（与后端 model.StreamKey 是同一约定）。
// 3. 播放元素只有一个：由 contexts/PlayerContext.tsx 用 new Audio() 创建并持有。不得渲染 <audio>/<video>，
//    不得在别处 new Audio() 或 createElement('audio'|'video')。渲染出来的元素一旦绑上共享的 audioRef，
//    挂载/卸载时 React 会替换或置空 ref，控制与音源就会落在不同元素上。
// 4. hls.js（gzip 约 160 kB）只能由 src/utils/hls.ts 按需动态导入；其他地方（含子路径与转导出）只允许类型导入，
//    值导入会把它拉回首屏。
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

const streamUrlOwner = path.join(root, 'utils', 'stream.ts');
const hlsOwner = path.join(root, 'utils', 'hls.ts');
const playerOwner = path.join(root, 'contexts', 'PlayerContext.tsx');

// 字符串字面量与模板字符串的各段文本（不含注释）
function literalText(node) {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) return node.text;
  return null;
}

// 'hls.js' 及其子路径（'hls.js/dist/hls.light.mjs'）
const isHlsModule = (node) =>
  !!node && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) && /^hls\.js(\/|$)/.test(node.text);

// 编译后是否仍会在运行时加载该模块：import type、以及具名导入全为 type 的会被删除
function loadsAtRuntime(clause) {
  if (!clause) return true; // import 'x'
  if (clause.isTypeOnly) return false;
  if (clause.name) return true; // 默认导入
  const bindings = clause.namedBindings;
  if (!bindings) return false;
  return ts.isNamespaceImport(bindings) || bindings.elements.some((e) => !e.isTypeOnly);
}

function reexportsAtRuntime(node) {
  if (node.isTypeOnly) return false;
  const clause = node.exportClause;
  return !clause || ts.isNamespaceExport(clause) || clause.elements.some((e) => !e.isTypeOnly);
}

const isMediaTag = (text) => text === 'audio' || text === 'video';

const problems = [];
for (const file of files(root)) {
  const source = ts.createSourceFile(file, fs.readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true);
  const isFile = (owner) => path.resolve(file) === path.resolve(owner);
  const report = (node, message) => {
    const { line } = source.getLineAndCharacterOfPosition(node.getStart());
    problems.push(`${file}:${line + 1}: ${message}`);
  };

  const visit = (node) => {
    // 规则 2：流 URL
    const text = literalText(node);
    if (text !== null && text.includes('streams/') && !isFile(streamUrlOwner)) {
      report(node, '手拼了流 URL，改用 utils/stream.ts 的 streamPlaylistUrl');
    }

    // 规则 3：播放元素
    if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && isMediaTag(node.tagName.getText())) {
      report(node, `渲染了 <${node.tagName.getText()}>，播放元素只能用 PlayerContext 的 audioRef`);
    }
    if (ts.isNewExpression(node) && node.expression.getText() === 'Audio' && !isFile(playerOwner)) {
      report(node, 'new Audio() 只能在 contexts/PlayerContext.tsx，其他地方用 PlayerContext 的 audioRef');
    }
    if (
      ts.isCallExpression(node) &&
      /(^|\.)createElement$/.test(node.expression.getText()) &&
      node.arguments[0] && ts.isStringLiteral(node.arguments[0]) && isMediaTag(node.arguments[0].text)
    ) {
      report(node, `createElement('${node.arguments[0].text}') 会造出第二个播放元素，改用 PlayerContext 的 audioRef`);
    }

    // 规则 4：hls.js
    if (ts.isImportDeclaration(node) && isHlsModule(node.moduleSpecifier) && loadsAtRuntime(node.importClause)) {
      report(node, '值导入了 hls.js，改用 utils/hls.ts 的 HlsAttachment（类型可用 import type）');
    }
    if (ts.isExportDeclaration(node) && isHlsModule(node.moduleSpecifier) && reexportsAtRuntime(node)) {
      report(node, '转导出了 hls.js 的值，改用 utils/hls.ts 的 HlsAttachment');
    }
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword && isHlsModule(node.arguments[0]) && !isFile(hlsOwner)) {
      report(node, '动态导入 hls.js 只能在 utils/hls.ts');
    }

    // 规则 1：凭据不进控制台
    if (ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression) && node.expression.expression.getText() === 'console') {
      const found = node.arguments.map(leak).find(Boolean);
      if (found) report(node, `console.${node.expression.name.text} 输出了 ${found}`);
    }

    ts.forEachChild(node, visit);
  };
  visit(source);
}

if (problems.length) {
  console.error(problems.join('\n'));
  process.exit(1);
}
