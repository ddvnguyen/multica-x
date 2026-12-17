import ts from 'typescript';
import { readFileSync, writeFileSync, readdirSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';

const ROOT = process.cwd();
const moved = JSON.parse(readFileSync('/mnt/workspace/tmp/m963/moved.json', 'utf8'));
const movedSets = { inbox: new Set(moved.inbox), issues: new Set(moved.issues) };
const movedFirsts = {};
for (const ns of ['inbox','issues']) {
  const byFirst = {};
  for (const p of moved[ns]) { const f = p.split('.')[0]; byFirst[f] = (byFirst[f] || 0) + 1; }
  movedFirsts[ns] = new Set(Object.entries(byFirst).filter(([, n]) => n >= 2).map(([f]) => f));
}

function* walk(dir) {
  for (const e of readdirSync(dir)) {
    if (e === 'node_modules' || e.startsWith('.')) continue;
    const p = join(dir, e);
    const st = statSync(p);
    if (st.isDirectory()) yield* walk(p);
    else if (/\.tsx?$/.test(e) && !e.endsWith('.test.ts') && !e.endsWith('.test.tsx')) yield p;
  }
}

function chainPath(node) {
  const parts = [];
  let cur = node;
  while (ts.isPropertyAccessExpression(cur)) { parts.unshift(cur.name.text); cur = cur.expression; }
  if (ts.isElementAccessExpression(cur)) {
    let e = cur.expression; const tail = [];
    while (ts.isPropertyAccessExpression(e)) { tail.unshift(e.name.text); e = e.expression; }
    if (ts.isIdentifier(e) && e.text === '$') { parts.unshift(...tail); parts.push(null); return parts; }
    return null;
  }
  if (ts.isIdentifier(cur) && cur.text === '$') return parts;
  return null;
}

let filesChanged = 0, totalCalls = 0;
for (const base of ['packages/views', 'apps/web', 'apps/desktop']) {
  for (const file of walk(join(ROOT, base))) {
    if (file.includes('/locales/')) continue;
    const src = readFileSync(file, 'utf8');
    if (!src.includes('useT(')) continue;
    const sf = ts.createSourceFile(file, src, ts.ScriptTarget.Latest, true);
    const parent = new Map();
    const all = [];
    const collect = (n, p) => { parent.set(n, p); all.push(n); ts.forEachChild(n, c => collect(c, n)); };
    collect(sf, null);
    const ancestors = (n) => { const a = []; let c = n; while (c) { a.push(c); c = parent.get(c); } return a; };
    const bindings = [];
    for (const node of all) {
      if (ts.isVariableDeclaration(node) && node.initializer && ts.isCallExpression(node.initializer) &&
          ts.isIdentifier(node.initializer.expression) && node.initializer.expression.text === 'useT' &&
          node.initializer.arguments.length >= 1 && ts.isStringLiteral(node.initializer.arguments[0]) &&
          ts.isObjectBindingPattern(node.name)) {
        const ns = node.initializer.arguments[0].text;
        const stmt = node.parent.parent;
        for (const el of node.name.elements) {
          const prop = el.propertyName ? el.propertyName.text : el.name.text;
          if (prop === 't' && ts.isIdentifier(el.name)) {
            bindings.push({ alias: el.name.text, ns, decl: node, stmt, scope: stmt.parent, used: false, moctAlias: null });
          }
        }
      }
    }
    if (!bindings.some(b => b.ns === 'issues' || b.ns === 'inbox')) continue;
    const declaredNames = new Set();
    for (const n of all) if (ts.isVariableDeclaration(n) && ts.isIdentifier(n.name)) declaredNames.add(n.name.text);
    const findBinding = (alias, callNode) => {
      const anc = ancestors(callNode);
      let best = null;
      for (const b of bindings) {
        if (b.alias !== alias || b.decl.end > callNode.getStart(sf)) continue;
        if (!anc.includes(b.scope)) continue;
        const span = b.scope.end - b.scope.getStart(sf);
        if (!best || span < best.span) best = { b, span };
      }
      return best ? best.b : null;
    };
    const moctAliasFor = (b) => {
      if (b.moctAlias) return b.moctAlias;
      const anc = ancestors(b.stmt);
      for (const cand of bindings) {
        if (cand.ns === 'moct' && anc.includes(cand.scope) && cand.decl.end <= b.stmt.end + 5) { /* same-ish scope */ }
      }
      // existing moct binding whose scope chain contains our stmt and declared anywhere in that scope before stmt end
      for (const cand of bindings) {
        if (cand.ns !== 'moct') continue;
        if (ancestors(b.stmt).includes(cand.scope)) { b.moctAlias = cand.alias; return b.moctAlias; }
      }
      let seq = 1, name = 'tMoct';
      while (declaredNames.has(name)) { seq += 1; name = 'tMoct' + seq; }
      declaredNames.add(name);
      b.moctAlias = name;
      b.insertAfter = b.stmt;
      return name;
    };
    const edits = [];
    for (const node of all) {
      if (!ts.isCallExpression(node) || !ts.isIdentifier(node.expression) || node.arguments.length < 1) continue;
      const arg0 = node.arguments[0];
      if (!ts.isArrowFunction(arg0) || arg0.parameters.length < 1 || !ts.isIdentifier(arg0.parameters[0].name) || arg0.parameters[0].name.text !== '$') continue;
      const b = findBinding(node.expression.text, node);
      if (!b || (b.ns !== 'issues' && b.ns !== 'inbox')) continue;
      const parts = chainPath(arg0.body);
      if (!parts) continue;
      const staticParts = parts.filter(p => p !== null);
      const isDyn = parts.includes(null);
      const full = staticParts.join('.');
      let hit = movedSets[b.ns].has(full);
      if (!hit && isDyn && staticParts.length >= 1 && movedFirsts[b.ns].has(staticParts[0])) hit = true;
      if (!hit) continue;
      const moctAlias = moctAliasFor(b);
      b.used = true;
      totalCalls += 1;
      edits.push({ pos: node.expression.getStart(sf), end: node.expression.end, text: moctAlias });
      const dollar = arg0.body.getFirstToken(sf);
      edits.push({ pos: dollar.end, end: dollar.end, text: '.' + b.ns });
    }
    if (!edits.length) continue;
    const inserted = new Set();
    for (const b of bindings) {
      if (b.used && b.insertAfter && !inserted.has(b.insertAfter)) {
        inserted.add(b.insertAfter);
        const names = bindings.filter(x => x.insertAfter === b.insertAfter && x.used).map(x => x.moctAlias);
        const stmt = b.insertAfter;
        const lineStart = src.lastIndexOf('\n', stmt.getStart(sf)) + 1;
        const indent = src.slice(lineStart, stmt.getStart(sf));
        edits.push({ pos: stmt.end, end: stmt.end, text: '\n' + indent + 'const { t: ' + names[0] + ' } = useT("moct");' });
      }
    }
    edits.sort((x, y) => y.pos - x.pos);
    let out = src;
    for (const e of edits) out = out.slice(0, e.pos) + e.text + out.slice(e.end);
    writeFileSync(file, out);
    filesChanged += 1;
    console.log('rewrote', relative(ROOT, file), edits.length);
  }
}
console.log('files changed:', filesChanged, 'calls:', totalCalls);
