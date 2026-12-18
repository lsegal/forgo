# forgo docs sources

This directory holds the source of the docs published at
<https://lsegal.github.io/forgo/docs/>. `site/build/build.mjs` turns it into
static pages, a docs index, sidebar navigation, previous/next links and a
search index. The Pages workflow (`.github/workflows/pages.yml`) runs the
build on every push to the release branch that touches `site/`.

## Adding a page

1. Write the page as `site/docs/<section>/<name>.md` (Markdown) or `.html`
   (an HTML fragment). Start it with front matter:

   ```markdown
   ---
   title: `with` — close a resource however a block is left
   nav: `with`
   description: One sentence shown under the title, on the index and in search.
   ---
   Body text. Use `## Heading` (or `<h2>`) for sections: they get ids, appear
   under "On this page" and are searched separately.
   ```

   `title` is required; backticks mark code. `nav` is a shorter label for the
   sidebar and previous/next links (defaults to `title`).

2. List `<section>/<name>` in `nav.json`, in the section and position where it
   belongs. The order in `nav.json` is the order of the sidebar, the index and
   previous/next.

That's all: the build fails if a source file isn't listed in `nav.json`, or a
listed page has no source, so a page can't go missing from navigation or
search.

Other front matter:

- `include: <path>` takes the page body from another file in the repository,
  relative to the page source (for example `../../../doc/go_spec.html`), so
  that file stays the single source. Any body in the page itself is shown
  above the included document. Relative links in an included README point at
  GitHub; relative links in an included site page (under `site/`) stay on
  the site.
- `sections: <id>, <id>` (with `include:`) keeps only the contents of those
  `<section id="...">` elements of the included page, in that order.
  `runtime/benchmarks.html` uses it to show `site/benchmarks.html`'s results
  and methodology, so the benchmark results have one rendering, written by
  `bench/report`.
- `legacy: <id>, <id>` lists anchors of the old single-page `docs.html` that
  this page now holds; `docs.html#<id>` redirects here.

Link to another page relatively (`../runtime/nogc.html#nogc-strict`). Fenced
code blocks tagged `go`, `sh`, `json` or `sql` are highlighted the way the
rest of the site does it. `node site/build/md2html.mjs < snippet.md` renders
Markdown for pasting into an `.html` page.

## Building and testing

```sh
cd site
npm ci
npm test           # builds into a temp dir; checks links, anchors, search, redirects
npm run build      # writes ../_site; serve it with: python3 -m http.server -d ../_site
```
