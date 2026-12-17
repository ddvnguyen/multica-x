import json, re, os
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
locdir = os.path.join(ROOT, 'packages/views/locales')
def flatten(d, p=''):
    out = []
    for k, v in d.items():
        if isinstance(v, dict): out += flatten(v, p+k+'.')
        else: out.append(p+k)
    return out
def norm(k):
    return re.sub(r'_(one|few|many|other)$', '_count', k)
en = {}
for f in os.listdir(os.path.join(locdir, 'en')):
    if f.endswith('.json'):
        en[f[:-5]] = [norm(k) for k in flatten(json.load(open(os.path.join(locdir, 'en', f))))]
path = os.path.join(locdir, 'fork-owned-keys.ts')
lines = open(path).read().split('\n')
out = []
ns = None
kept = dropped = 0
for line in lines:
    m = re.match(r'^  ([a-z0-9_-]+): \[$', line)
    if m: ns = m.group(1)
    if ns and re.match(r'^    "', line):
        prefix = line.strip().strip(',').strip('"')
        keys = en.get(ns, [])
        ok = any(k == prefix or k.startswith(prefix + '.') or k == prefix + '_count' for k in keys)
        if not ok:
            dropped += 1
            continue
        kept += 1
    out.append(line)
    m2 = re.match(r'^  \],$', line)
    if m2: ns = None
open(path, 'w').write('\n'.join(out))
print('kept', kept, 'dropped stale', dropped)
