import json, os, subprocess
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
L = os.path.join(ROOT, 'packages/views/locales')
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
def dump(rel, data):
    with open(os.path.join(L, rel), 'w', encoding='utf-8') as f:
        json.dump(data, f, ensure_ascii=False, indent=2); f.write('\n')
# EN keys added by M-1008 (fe82af0bb..588cf74bd) per namespace
for ns in ['issues', 'settings']:
    rel = 'packages/views/locales/en/'+ns+'.json'
    before = flatten(json.loads(subprocess.run(['git','-C',ROOT,'show','fe82af0bb:'+rel], capture_output=True, text=True).stdout))
    after = flatten(json.load(open(os.path.join(ROOT, rel))))
    added = {k: v for k, v in after.items() if k not in before}
    print(ns, 'M-1008 added EN keys:', sorted(added))
    if not added: continue
    for loc in sorted(os.listdir(L)):
        if loc == 'en' or not os.path.isdir(os.path.join(L, loc)): continue
        p = loc+'/'+ns+'.json'
        data = json.load(open(os.path.join(L, p)))
        flat = flatten(data)
        n = 0
        for k, v in added.items():
            if k not in flat:
                set_path(data, k, v); n += 1
        if n: dump(p, data); print(' ', loc, 'backfilled', n)
# Remove empty dialog object left in pt-BR issues.json
p = 'pt-BR/issues.json'
data = json.load(open(os.path.join(L, p)))
if isinstance(data.get('dialog'), dict) and not data['dialog']:
    del data['dialog']; dump(p, data); print('removed empty pt-BR dialog')
