#!/usr/bin/env python3
"""In-site link checker for the docs site.

Scope (docs is a standalone VitePress site; root = English, /zh/ = Chinese):
  1. markdown links ](href) in all pages (code fences excluded)
  2. link: values in frontmatter (home layout actions/features, frontmatter sidebar)
  3. nav/sidebar link values in docs/.vitepress/config.ts

In-site targets must resolve: /x maps to docs/x.md, /zh/x maps to docs/zh/x.md;
relative paths resolve against the page's directory; non-.md targets (images etc.) require the file to exist.
External links (http/https, mailto:, tel:) and bare anchors are not checked.

Exit code: 0 when the dead-link count is 0, otherwise 1.
Usage: python3 tool/docs_check_links.py
"""
import os
import posixpath
import re
import sys

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DOCS = os.path.join(REPO, "docs")
CONFIG = os.path.join(DOCS, ".vitepress", "config.ts")
IGNORE_DIRS = {"node_modules", ".vitepress", "review", "public"}

FENCE = re.compile(r"^ {0,3}(```|~~~)")
MD_LINK = re.compile(r"\]\(([^()\s]+)(?:\s+\"[^\"]*\")?\)")
FM_LINK = re.compile(r"^\s*link:\s*['\"]?([^'\"\s#]+)")
CFG_LINK = re.compile(r"link:\s*'([^']+)'")
EXTERNAL = ("http://", "https://", "//", "mailto:", "tel:", "javascript:")


def page_map():
    """Site URL -> on-disk file (docs-relative)."""
    pages = {}
    for root, dirs, names in os.walk(DOCS):
        dirs[:] = [d for d in dirs if d not in IGNORE_DIRS]
        for n in names:
            if n.endswith(".md"):
                rel = os.path.relpath(os.path.join(root, n), DOCS)
                pages[rel[:-3]] = rel
    return pages


PAGES = page_map()
dead = []


def add_dead(src, line_no, href, why):
    dead.append(f"{src}:{line_no}: {href} ({why})")


def check_target(href, src, line_no):
    if href.startswith(EXTERNAL) or href.startswith("#") or href == "":
        return
    body = href.split("#")[0].split("?")[0]
    if body == "":
        return
    if body.startswith("/"):
        stem = body[1:]
        if stem.endswith(".md"):
            stem = stem[:-3]
        if stem in PAGES:
            return
        if os.path.exists(os.path.join(DOCS, "public", body[1:])):
            return  # public/ asset is served at the site root by VitePress
        add_dead(src, line_no, href, "no such page or public asset")
        return
    rel = posixpath.normpath(posixpath.join(posixpath.dirname(src), body))
    if rel.startswith(".."):
        add_dead(src, line_no, href, "escapes docs/")
        return
    if rel.endswith(".md") or rel in PAGES or os.path.exists(os.path.join(DOCS, rel + ".md")):
        # docs target: resolves to an .md page
        stem = rel[:-3] if rel.endswith(".md") else rel
        if stem not in PAGES:
            add_dead(src, line_no, href, "no such page")
    else:
        # asset target: requires the file to exist
        if not os.path.exists(os.path.join(DOCS, rel)):
            add_dead(src, line_no, href, "no such file")


def fm_range(lines):
    """Frontmatter line range (1-based; first line must be ---); (0, 0) when absent."""
    if not lines or lines[0].rstrip("\n") != "---":
        return 0, 0
    for i in range(1, len(lines)):
        if lines[i].rstrip("\n") == "---":
            return 1, i + 1  # open interval (0..i), between the two --- lines
    return 1, len(lines)


def check_pages():
    for stem in sorted(PAGES):
        src = PAGES[stem]  # docs-relative path
        lines = open(os.path.join(DOCS, src), encoding="utf-8").read().split("\n")
        f_start, f_end = fm_range(lines)
        fence = False
        for i, ln in enumerate(lines, 1):
            if FENCE.match(ln):
                fence = not fence
                continue
            if fence:
                continue
            if f_start < i <= f_end:
                m = FM_LINK.match(ln)
                if m:
                    check_target(m.group(1), src, i)
                continue
            for href in MD_LINK.findall(ln):
                check_target(href, src, i)


def check_config():
    if not os.path.exists(CONFIG):
        return
    for i, ln in enumerate(open(CONFIG, encoding="utf-8"), 1):
        for href in CFG_LINK.findall(ln):
            check_target(href, ".vitepress/config.ts", i)


check_pages()
check_config()
for d in dead:
    print(d)
print(f"dead_links={len(dead)}")
sys.exit(1 if dead else 0)
