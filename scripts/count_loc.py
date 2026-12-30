import os, collections, sys

root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
exclude_dirs = {"node_modules", ".git", "dist", "bin", "vendor"}

cats = collections.defaultdict(lambda: [0, 0, 0, 0, 0])  # files, total, comment, code, blank


def category(path, ext):
    rel = os.path.relpath(path, root).replace("\\", "/")
    parts = rel.split("/")
    if "dist" in parts:
        return None
    if rel.startswith("web/"):
        if ext in (".ts", ".tsx", ".css", ".html", ".js"):
            return "前端 (TS/TSX/CSS)"
        if ext == ".go":
            return "Go 源码"
        return None
    if ext == ".go":
        return "Go 测试" if path.endswith("_test.go") else "Go 源码"
    if ext == ".py":
        return "Python"
    if ext == ".md":
        return "文档 (Markdown)"
    return "配置 (JSON/YAML/其他)"


def is_comment_line(s, ext):
    s = s.strip()
    if ext == ".go":
        return s.startswith("//")
    if ext in (".ts", ".tsx", ".js", ".css"):
        return s.startswith("//") or s.startswith("/*") or s.startswith("*")
    if ext == ".py":
        return s.startswith("#")
    return False


for dirpath, dirnames, filenames in os.walk(root):
    dirnames[:] = [d for d in dirnames if d not in exclude_dirs]
    for fn in filenames:
        p = os.path.join(dirpath, fn)
        ext = os.path.splitext(fn)[1].lower()
        if fn in ("Dockerfile", "Makefile"):
            ext = ""
        cat = category(p, ext)
        if cat is None:
            continue
        try:
            with open(p, encoding="utf-8", errors="replace") as f:
                lines = f.readlines()
        except Exception:
            continue
        st = cats[cat]
        st[0] += 1
        st[1] += len(lines)
        for ln in lines:
            if ln.strip() == "":
                st[4] += 1
            elif is_comment_line(ln, ext):
                st[2] += 1
            else:
                st[3] += 1

order = ["Go 源码", "Go 测试", "前端 (TS/TSX/CSS)", "Python", "文档 (Markdown)", "配置 (JSON/YAML/其他)"]
print(f"{'类别':<20}{'文件':>6}{'总行数':>10}{'代码行':>10}{'注释':>8}{'空行':>8}")
tot = [0, 0, 0, 0, 0]
for c in order:
    if c in cats:
        st = cats[c]
        for i in range(5):
            tot[i] += st[i]
        print(f"{c:<20}{st[0]:>6}{st[1]:>10}{st[3]:>10}{st[2]:>8}{st[4]:>8}")
print("-" * 62)
print(f"{'合计':<20}{tot[0]:>6}{tot[1]:>10}{tot[3]:>10}{tot[2]:>8}{tot[4]:>8}")
