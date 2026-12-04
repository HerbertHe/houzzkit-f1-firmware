#!/usr/bin/env python3
"""Check rendered links, fragments and accidental generated files."""
from html.parser import HTMLParser
from pathlib import Path
import subprocess
from urllib.parse import unquote, urlsplit

ROOT = Path(__file__).resolve().parents[2]


class Page(HTMLParser):
    def __init__(self, text):
        super().__init__()
        self.ids = set()
        self.links = []
        self.feed(text)

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if attrs.get("id"):
            self.ids.add(attrs["id"])
        key = "href" if tag in ("a", "link") else "src"
        if attrs.get(key):
            self.links.append(attrs[key])


def main():
    tracked = subprocess.check_output(["git", "ls-files", "-z"], cwd=ROOT).decode().split("\0")
    for path in tracked:
        generated = path.startswith("docs/") and any(
            marker in path for marker in ("/.vitepress/dist/", "/.vitepress/cache/", "/.vitepress/.temp/")
        )
        if "node_modules" in Path(path).parts or path.startswith("dist/") or generated:
            raise ValueError(f"generated documentation file is tracked: {path}")
    dist = ROOT / "docs/.vitepress/dist"
    pages = {p.resolve(): Page(p.read_text()) for p in dist.rglob("*.html")}
    if (dist / "index.html").resolve() not in pages:
        raise ValueError("documentation build has no index.html")
    for source, page in pages.items():
        if source.name != "404.html" and "<h1" not in source.read_text():
            raise ValueError(f"{source}: missing rendered page content")
        for value in page.links:
            link = urlsplit(value)
            if link.scheme or link.netloc:
                continue
            path = unquote(link.path)
            target = ((dist / path.lstrip("/")) if path.startswith("/") else source.parent / path).resolve() if path else source
            if not target.is_relative_to(dist.resolve()):
                raise ValueError(f"{source.name}: link escapes the site: {value}")
            if target.is_dir():
                target /= "index.html"
            if not target.exists():
                raise ValueError(f"{source.relative_to(dist.resolve())}: missing resource {value}")
            if link.fragment and target in pages and unquote(link.fragment) not in pages[target].ids:
                raise ValueError(f"{source.relative_to(dist.resolve())}: missing heading {value}")
    if (dist / "CNAME").read_text().strip() != "houzzkit.ibert.me":
        raise ValueError("site CNAME does not match its configured domain")
    print(f"Documentation checks passed ({len(pages)} HTML pages)")


if __name__ == "__main__":
    main()
