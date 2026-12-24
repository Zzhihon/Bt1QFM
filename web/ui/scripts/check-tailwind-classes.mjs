// 源码里的类与样式表两边对得上，由 make web-check 在 yarn build 之后运行。
// 用法：node scripts/check-tailwind-classes.mjs [src 目录] [构建产物目录]
//
// 一、源码里写的 Tailwind 类都要在构建出的 CSS 里有规则。
//
// Tailwind 遇到不认识的类不报错，只是不生成样式。批次 101 之前，cyber 主题色定义成 var(--x)，
// border-cyber-secondary/20 这类带透明度的写法全部不生成，加上未定义的 text-cyber-muted、没装插件的 scrollbar-*，
// 共 71 种、近 300 处类没有效果（深色主题下输入框是白底白边）。
// 这里取 .ts/.tsx 里全部字符串字面量（含模板字符串的各段），只看以颜色、阴影等工具类前缀开头的词，
// 在产物 CSS 里找不到对应的类选择器就报错。布局类（flex、p-4…）不检查：拼错的几率小，前缀又太泛。
//
// 二、src/index.css 自己定义的类都要有源码用到。批次 104 之前，index.css 留着 20 个没人用的类
// （cyber-button、cyber-card、tooltip…）和只覆盖这些类的整段 .theme-minimal，读样式时分不清哪些还在生效。
import fs from 'node:fs';
import path from 'node:path';
import ts from 'typescript';

const root = process.argv[2] ?? 'src';
const distDir = process.argv[3] ?? 'dist';

const checkedPrefixes = ['text-', 'bg-', 'border-', 'shadow-', 'scrollbar', 'from-', 'via-', 'to-', 'ring-', 'divide-', 'placeholder-', 'fill-', 'stroke-', 'outline-', 'drop-shadow'];
const classLike = /^[a-z0-9:\-/[\].%#!]+$/;

function files(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) return files(p);
    return /\.(ts|tsx)$/.test(e.name) ? [p] : [];
  });
}

const assets = path.join(distDir, 'assets');
const css = fs.readdirSync(assets).filter((f) => f.endsWith('.css')).map((f) => fs.readFileSync(path.join(assets, f), 'utf8')).join('\n');
if (!css) {
  console.error(`${assets} 里没有 CSS：先运行 yarn build`);
  process.exit(1);
}
// CSS 选择器里的特殊字符要转义：hover:bg-x/50 → .hover\:bg-x\/50
const selectorOf = (token) => '.' + token.replace(/[:/.[\]%#!]/g, (c) => '\\' + c);

const problems = [];
// 源码里出现过的类（去掉 hover: 等变体与 ! 前缀），供第二项检查
const used = new Set();
for (const file of files(root)) {
  const source = ts.createSourceFile(file, fs.readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true);
  const visit = (node) => {
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) || ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) {
      for (const token of node.text.split(/\s+/)) {
        const utility = token.split(':').at(-1).replace(/^!/, '');
        used.add(utility);
        if (!classLike.test(token) || !checkedPrefixes.some((p) => utility.startsWith(p))) continue;
        if (!css.includes(selectorOf(token))) {
          const { line } = source.getLineAndCharacterOfPosition(node.getStart());
          problems.push(`${file}:${line + 1}: 类 ${token} 没有生成样式（Tailwind 不认识它：拼写、透明度档位或缺少的颜色定义）`);
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

// 只看选择器：每个 { 之前的文字；声明（如 0.3s）在最后一个 { 之后，不会被当成类
const stylesheet = path.join(root, 'index.css');
const selectors = fs.readFileSync(stylesheet, 'utf8').replace(/\/\*[\s\S]*?\*\//g, '').split('}').flatMap((chunk) => chunk.split('{').slice(0, -1));
const defined = new Set(selectors.flatMap((selector) => [...selector.matchAll(/\.([a-zA-Z_][\w-]*)/g)].map(([, name]) => name)));
for (const name of defined) {
  if (!used.has(name)) problems.push(`${stylesheet}: 类 .${name} 没有源码用到，删掉这条样式`);
}

if (problems.length) {
  console.error(problems.join('\n'));
  process.exit(1);
}
