import re
def edit(path, pairs):
    s = open(path).read()
    for old, new in pairs:
        assert old in s, (path, old[:60])
        s = s.replace(old, new, 1)
    open(path, 'w').write(s)
    print('edited', path)

IMP_NEW = 'import { isImeComposing } from "@multica/core/utils";\n'
def add_import(path):
    s = open(path).read()
    if 'isImeComposing' in s and '@multica/core/utils' in s: return
    lines = s.split('\n')
    for i, l in enumerate(lines):
        if l.startswith('import '):
            lines.insert(i, IMP_NEW.rstrip('\n'))
            break
    open(path, 'w').write('\n'.join(lines))

files = [
 'packages/views/issues/components/ask-free-text.tsx',
 'packages/views/issues/components/open-questions-section.tsx',
 'packages/views/issues/components/plan-section-editor.tsx',
 'packages/views/issues/components/run-steer-controls.tsx',
 'packages/views/moct/memory.tsx',
 'packages/views/moct/settings.tsx',
 'packages/views/settings/components/tiers-tab.tsx',
]
for f in files: add_import(f)

edit(files[0], [("onKeyDown={(event) => {\n          onKeyDown?.(event);\n          if (event.defaultPrevented || event.nativeEvent.isComposing) return;", "onKeyDown={(event) => {\n          if (isImeComposing(event)) return;\n          onKeyDown?.(event);\n          if (event.defaultPrevented) return;")])
edit(files[1], [("onKeyDown={(e) => {\n            if (e.key === \"Enter\") submit(text);", "onKeyDown={(e) => {\n            if (isImeComposing(e)) return;\n            if (e.key === \"Enter\") submit(text);")])
edit(files[2], [("const onKey = (event: KeyboardEvent<HTMLFormElement>): void => {", "const onKey = (event: KeyboardEvent<HTMLFormElement>): void => {\n    if (isImeComposing(event)) return;")])
edit(files[3], [("if (event.key !== \"Enter\" || event.nativeEvent.isComposing) return;", "if (isImeComposing(event)) return;\n              if (event.key !== \"Enter\") return;")])
edit(files[4], [("onKeyDown={(event) => {\n              if (event.key === \"Enter\") {", "onKeyDown={(event) => {\n              if (isImeComposing(event)) return;\n              if (event.key === \"Enter\") {")])
edit(files[5], [("onKeyDown={(event) => {\n          if (event.key === \"Enter\") {", "onKeyDown={(event) => {\n          if (isImeComposing(event)) return;\n          if (event.key === \"Enter\") {")])
edit(files[6], [("onKeyDown={(e) => {\n                        if (e.key === \"Enter\") void handleRename(entry.key);", "onKeyDown={(e) => {\n                        if (isImeComposing(e)) return;\n                        if (e.key === \"Enter\") void handleRename(entry.key);"), ("onKeyDown={(e) => {\n                if (e.key === \"Enter\") void handleCreate();", "onKeyDown={(e) => {\n                if (isImeComposing(e)) return;\n                if (e.key === \"Enter\") void handleCreate();")])
print('done')
