import json, os, re, subprocess
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
L = os.path.join(ROOT, 'packages/views/locales')
def load(p): return json.load(open(os.path.join(L, p)))
def flatten(d, p=''):
    out = {}
    for k, v in d.items():
        if isinstance(v, dict): out.update(flatten(v, p+k+'.'))
        else: out[p+k] = v
    return out
def set_path(d, path, value):
    parts = path.split('.'); cur = d
    for part in parts[:-1]: cur = cur.setdefault(part, {})
    cur[parts[-1]] = value
def del_path(d, path):
    parts = path.split('.'); cur = d
    for part in parts[:-1]: cur = cur.get(part, {})
    cur.pop(parts[-1], None)
def dump(rel, data):
    with open(os.path.join(L, rel), 'w', encoding='utf-8') as f:
        json.dump(data, f, ensure_ascii=False, indent=2); f.write('\n')

en_issues = flatten(load('en/issues.json'))
pt_issues = load('pt-BR/issues.json')
pt_flat = flatten(pt_issues)
extra = sorted(set(pt_flat) - set(en_issues))
print('pt-BR extra keys:', extra)
pt_moct = load('pt-BR/moct.json')
for path in extra:
    set_path(pt_moct.setdefault('issues', {}), path, pt_flat[path])
    del_path(pt_issues, path)
# prune emptied subtrees in pt-BR issues (dialog/display may still hold upstream keys; leave structure)
missing = sorted(set(en_issues) - set(flatten(pt_issues)))
print('pt-BR missing after extra-move:', len(missing))
pt_moct_flat = flatten(pt_moct.get('issues', {}))
restored = []
for path in missing:
    # pt-BR fork translations live under moct.issues.<path>
    if path in pt_moct_flat:
        set_path(pt_issues, path, pt_moct_flat[path]); restored.append(path)
print('restored from pt-BR moct:', len(restored), 'still missing:', len(missing)-len(restored))
print(sorted(set(missing)-set(restored))[:10])
dump('pt-BR/issues.json', pt_issues)
dump('pt-BR/moct.json', pt_moct)

# Re-prune fork-owned-keys.ts against current EN bundles (file == RESOURCES.en.*)
def norm(k): return re.sub(r'_(one|few|many|other)$', '_count', k)
en = {}
for f in os.listdir(os.path.join(L, 'en')):
    if f.endswith('.json'): en[f[:-5]] = [norm(k) for k in flatten(load('en/'+f))]
path = os.path.join(L, 'fork-owned-keys.ts')
lines = open(path).read().split('\n')
out = []; ns = None; kept = dropped = 0
for line in lines:
    m = re.match(r'^  ([a-z0-9_-]+): \[$', line)
    if m: ns = m.group(1)
    if ns and re.match(r'^    "', line):
        prefix = line.strip().strip(',').strip('"')
        keys = en.get(ns, [])
        if not any(k == prefix or k.startswith(prefix + '.') or k == prefix + '_count' for k in keys):
            dropped += 1; continue
        kept += 1
    out.append(line)
    if re.match(r'^  \],$', line): ns = None
open(path, 'w').write('\n'.join(out))
print('fork-owned kept', kept, 'dropped', dropped)
