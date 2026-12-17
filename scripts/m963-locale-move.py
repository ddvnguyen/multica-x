import json, subprocess, os, re, sys
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BASE = '2e230d5e40549caa4ccafa71fb444274dfaccfbd'
LOCALES = sorted(d for d in os.listdir(os.path.join(ROOT,'packages/views/locales')) if os.path.isdir(os.path.join(ROOT,'packages/views/locales',d)))

def show(ref, rel):
    r = subprocess.run(['git','-C',ROOT,'show',ref+':'+rel], capture_output=True, text=True)
    return json.loads(r.stdout) if r.returncode == 0 else {}

def flatten(d, p=''):
    out = {}
    for k, v in d.items():
        if isinstance(v, dict): out.update(flatten(v, p+k+'.'))
        else: out[p+k] = v
    return out

def set_path(d, path, value):
    parts = path.split('.')
    cur = d
    for part in parts[:-1]:
        cur = cur.setdefault(part, {})
    cur[parts[-1]] = value

def dump(path, data):
    with open(path, 'w', encoding='utf-8') as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
        f.write('\n')

added_by_ns = {}
for ns in ['inbox','issues']:
    rel = 'packages/views/locales/en/'+ns+'.json'
    added = set(flatten(show('HEAD', rel))) - set(flatten(show(BASE, rel)))
    added_by_ns[ns] = added
    print('en', ns, 'moving', len(added))

for loc in LOCALES:
    for ns in ['inbox','issues']:
        rel = 'packages/views/locales/'+loc+'/'+ns+'.json'
        head = show('HEAD', rel)
        headflat = flatten(head)
        added = set(headflat) - set(flatten(show(BASE, rel)))
        merged_path = os.path.join(ROOT, rel)
        mergedflat = flatten(json.load(open(merged_path))) if os.path.exists(merged_path) else {}
        present = added & set(mergedflat)
        if present:
            print('WARN', loc, ns, 'already in merged upstream file:', sorted(present)[:5], '... total', len(present))
            added -= present
        if not added: continue
        moct_path = os.path.join(ROOT, 'packages/views/locales/'+loc+'/moct.json')
        moct = json.load(open(moct_path)) if os.path.exists(moct_path) else {}
        sub = moct.setdefault(ns, {})
        for path in sorted(added):
            set_path(sub, path, headflat[path])
        dump(moct_path, moct)
        print(loc, ns, 'moved', len(added))

# Rewrite call sites: $.<ns>.<path> -> $.moct.<ns>.<path> for moved paths (en set)
import glob
count = 0
for base in ['packages/views', 'apps/web', 'apps/desktop', 'apps/mobile']:
    for path in glob.glob(os.path.join(ROOT, base, '**/*.ts*'), recursive=True):
        if 'node_modules' in path or '/locales/' in path: continue
        src = open(path, encoding='utf-8').read()
        orig = src
        for ns, paths in added_by_ns.items():
            # dynamic index on moved first segments (e.g. $.inbox.types[x])
            firsts = {p.split('.')[0] for p in paths}
            for seg in firsts:
                if sum(1 for p in paths if p.startswith(seg+'.')) == sum(1 for p in paths if p.split('.')[0]==seg):
                    src = src.replace('$.'+ns+'.'+seg+'[', '$.moct.'+ns+'.'+seg+'[')
            for p in sorted(paths, key=len, reverse=True):
                src = src.replace('$.'+ns+'.'+p, '$.moct.'+ns+'.'+p)
        if src != orig:
            open(path, 'w', encoding='utf-8').write(src)
            count += 1
            print('rewrote', os.path.relpath(path, ROOT))
print('files rewritten:', count)
