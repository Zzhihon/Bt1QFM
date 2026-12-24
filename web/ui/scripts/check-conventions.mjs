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
// 5. 导出要有别的文件导入（静态导入、转导出、import() 都算；入口 main.tsx 除外）。只在本文件用的去掉 export，
//    没人用的删除：留着的导出看起来像对外接口，改动时谁也不敢删（T-WEB-36）。只解析一跳别名，没人导入的转导出桶文件照样报出；
//    import * as、export *、import() 按整个模块算已用。只被 root 之外（如 e2e 页面）导入的导出会误报。
// 6. createContext<T> 的 T 里每个字段都要有读取方（属性访问或解构）。没人读的字段照样随 value 下发，
//    还会让人以为有调用方；value 里多带一个变化的值（如 toasts），所有消费方都会跟着重渲染。
// 7. 后端与页面同源：new WebSocket 的地址只能是 utils/socket.ts 的 wsUrl(...)。原来聊天按配置的后端地址、
//    房间按页面地址各拼一份，两条连接可能连到不同的源（T-WEB-64）；接口与流用相对地址，规则 2 已管流。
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

    // 规则 7：WebSocket 地址
    if (ts.isNewExpression(node) && node.expression.getText() === 'WebSocket') {
      const arg = node.arguments?.[0];
      if (!(arg && ts.isCallExpression(arg) && arg.expression.getText() === 'wsUrl')) {
        report(node, 'new WebSocket 的地址要用 utils/socket.ts 的 wsUrl(路径)：后端与页面同源');
      }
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

// 规则 5、6 要类型信息：按 tsconfig（找不到时用默认选项）把 root 下的文件建成一个 Program
const configPath = ts.findConfigFile(root, ts.sys.fileExists);
const options = configPath
  ? ts.parseJsonConfigFileContent(ts.readConfigFile(configPath, ts.sys.readFile).config, ts.sys, path.dirname(configPath)).options
  : { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler, allowImportingTsExtensions: true, noEmit: true };
const rootFiles = files(root).map((f) => path.resolve(f));
const program = ts.createProgram(rootFiles, options);
const checker = program.getTypeChecker();
const sources = rootFiles.map((f) => program.getSourceFile(f));
const walk = (node, fn) => { fn(node); ts.forEachChild(node, (child) => walk(child, fn)); };
const reportAt = (node, message) => {
  const sf = node.getSourceFile();
  problems.push(`${path.relative(process.cwd(), sf.fileName)}:${sf.getLineAndCharacterOfPosition(node.getStart()).line + 1}: ${message}`);
};
// 只解析一跳别名：import { X } from './barrel' 落在 barrel 自己的导出 X 上，而不是一路解析到最终声明——
// 否则 export { X } from './y' 这类转导出会让 y 的 X 与 barrel 的 X 互相"证明"有人用
const hop = (symbol) => (symbol && symbol.flags & ts.SymbolFlags.Alias ? checker.getImmediateAliasedSymbol(symbol) : symbol);

// 规则 5：导出要有别的文件导入。import * as ns、export *、import() 把目标模块的全部导出算作已用（粒度到模块）
const imported = new Set(); // 被导入的"模块自己的导出符号"
const importAll = (specifier) => {
  const mod = specifier && checker.getSymbolAtLocation(specifier);
  if (mod) for (const e of checker.getExportsOfModule(mod)) imported.add(e);
};
for (const sf of sources) walk(sf, (node) => {
  if (ts.isImportClause(node) && node.name) imported.add(hop(checker.getSymbolAtLocation(node.name)));
  if (ts.isImportSpecifier(node)) imported.add(hop(checker.getSymbolAtLocation(node.name)));
  if (ts.isNamespaceImport(node)) importAll(node.parent.parent.moduleSpecifier);
  if (ts.isExportDeclaration(node) && node.moduleSpecifier) {
    if (!node.exportClause || ts.isNamespaceExport(node.exportClause)) importAll(node.moduleSpecifier);
    else for (const el of node.exportClause.elements) imported.add(hop(checker.getSymbolAtLocation(el.name)));
  }
  if (ts.isImportTypeNode(node) && node.qualifier) imported.add(checker.getSymbolAtLocation(node.qualifier)); // 类型位置的 import('./t').T
  if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) importAll(node.arguments[0]);
});
const entry = path.resolve(root, 'main.tsx');
for (const sf of sources) {
  if (sf.fileName === entry) continue;
  const mod = checker.getSymbolAtLocation(sf);
  for (const e of mod ? checker.getExportsOfModule(mod) : []) {
    if (!imported.has(e)) reportAt(e.declarations?.[0] ?? sf, `导出 ${e.name} 没有别的文件导入：只在本文件用就去掉 export，没人用就删除`);
  }
}

// 规则 6：context 字段要有读取方。只看声明在 root 里的字段（T 是数组、DOM 类型时不把库成员算进来）
const inRoot = (decl) => decl && rootFiles.includes(decl.getSourceFile().fileName);
const contextFields = new Map(); // 字段 symbol -> context 类型名
for (const sf of sources) walk(sf, (node) => {
  if (!ts.isCallExpression(node) || !/(^|\.)createContext$/.test(node.expression.getText()) || !node.typeArguments?.length) return;
  const type = checker.getTypeFromTypeNode(node.typeArguments[0]);
  const value = type.isUnion() ? type.types.find((t) => !(t.flags & (ts.TypeFlags.Undefined | ts.TypeFlags.Null))) : type;
  for (const field of value?.getProperties() ?? []) {
    if (inRoot(field.declarations?.[0])) contextFields.set(field, checker.typeToString(value));
  }
});
const isAssignedTo = (node) =>
  ts.isBinaryExpression(node.parent) && node.parent.left === node && node.parent.operatorToken.kind === ts.SyntaxKind.EqualsToken;
const readFields = new Set();
for (const sf of sources) walk(sf, (node) => {
  if (ts.isPropertyAccessExpression(node) && !isAssignedTo(node)) readFields.add(checker.getSymbolAtLocation(node.name));
  if (ts.isBindingElement(node) && ts.isObjectBindingPattern(node.parent)) {
    const name = node.propertyName ?? node.name;
    if (ts.isIdentifier(name)) readFields.add(checker.getTypeAtLocation(node.parent).getProperty(name.text));
  }
});
for (const [field, contextType] of contextFields) {
  if (!readFields.has(field)) reportAt(field.declarations[0], `${contextType} 的字段 ${field.name} 没有读取方：从类型与 Provider 的 value 里删掉`);
}

if (problems.length) {
  console.error(problems.join('\n'));
  process.exit(1);
}
