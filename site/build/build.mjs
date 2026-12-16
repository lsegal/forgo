// Builds the forgo website into _site/ (or the directory given as the first
// argument): copies the static pages in site/ and generates the multi-page
// docs from site/docs/. Run with `npm run build` from site/. See
// site/docs/README.md for how to add a page.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
	GITHUB,
	GITHUB_TREE,
	collectIds,
	escapeHtml,
	inlineTitle,
	linkGrammar,
	loadDocs,
	normalizeHeadings,
	plainTitle,
	rebaseRelativeLinks,
	relUrl,
	renderMarkdown,
	rewriteLinks,
	searchChunks,
} from "./lib.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
export const SITE_DIR = path.resolve(here, "..");

// Files and directories in site/ that are build inputs, not site content.
const NOT_PUBLISHED = new Set(["build", "docs", "node_modules", "package.json", "package-lock.json"]);

const DS = "_ds/broadsheet-c68398cb-9570-4550-9137-ae31bbf70d1c";

export function build({ siteDir = SITE_DIR, outDir = path.resolve(siteDir, "../_site") } = {}) {
	const docsDir = path.join(siteDir, "docs");
	const { sections, pages } = loadDocs(docsDir);

	// Render every body first: links between pages need the full id index.
	const idIndex = new Map(); // element id -> page url
	const legacy = new Map(); // old docs.html anchor -> new url (front matter "legacy:")
	const goPaths = new Map(); // golang.org path (/ref/spec) -> page url
	for (const page of pages) {
		const render = (src, kind) => (kind === "md" ? renderMarkdown(src) : src);
		let raw = render(page.content, page.kind);
		if (page.includeDir) raw = rebaseRelativeLinks(raw, page.includeDir, page.url);
		if (page.goPath) raw = linkGrammar(raw);
		if (page.intro) raw = `<div class="docs-intro">\n${render(page.intro, page.introKind)}</div>\n${raw}`;
		const { html, headings } = normalizeHeadings(raw);
		page.body = html;
		page.headings = headings;
		page.ids = new Set(collectIds(html));
		for (const id of page.legacy) {
			if (legacy.has(id)) throw new Error(`${page.slug}: legacy anchor #${id} is already claimed by ${legacy.get(id)}`);
			legacy.set(id, page.url + (page.ids.has(id) ? "#" + id : ""));
			page.ids.add(id);
		}
		for (const id of page.ids) if (!idIndex.has(id)) idIndex.set(id, page.url);
		if (page.goPath) goPaths.set(page.goPath.replace(/\/$/, ""), page.url);
	}
	// Legacy docs.html section anchors map to the page itself.
	for (const page of pages) for (const id of page.legacy) idIndex.set(id, page.url);

	fs.rmSync(outDir, { recursive: true, force: true });
	fs.mkdirSync(outDir, { recursive: true });
	copyStatic(siteDir, outDir);

	const write = (url, content) => {
		const f = path.join(outDir, url);
		fs.mkdirSync(path.dirname(f), { recursive: true });
		fs.writeFileSync(f, content);
	};

	const search = [];
	for (const page of pages) {
		page.body = rewriteLinks(page.body, { fromUrl: page.url, ownIds: page.ids, idIndex, legacy, goPaths });
		write(page.url, pageHtml(page, { sections, pages }));
		for (const c of searchChunks(page.body)) {
			search.push({ p: plainTitle(page.title), s: page.section.title, h: c.heading, u: page.url + (c.id ? "#" + c.id : ""), x: c.text });
		}
	}
	write("docs/index.html", indexHtml({ sections, pages }));
	write("docs/search-index.json", JSON.stringify(search));
	for (const f of fs.readdirSync(path.join(here, "assets"))) {
		write(`docs/assets/${f}`, fs.readFileSync(path.join(here, "assets", f)));
	}
	write("docs.html", legacyRedirectHtml(legacy));
	return { sections, pages, search, idIndex, legacy };
}

function copyStatic(siteDir, outDir) {
	for (const ent of fs.readdirSync(siteDir, { withFileTypes: true })) {
		if (NOT_PUBLISHED.has(ent.name) || ent.name.startsWith(".")) continue;
		fs.cpSync(path.join(siteDir, ent.name), path.join(outDir, ent.name), { recursive: true });
	}
}

// ---------- templates ----------

const GITHUB_ICON = `<svg viewBox="0 0 16 16" width="16" height="16" fill="currentColor" aria-hidden="true"><path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8z"></path></svg>`;

const LOGO = `<svg viewBox="0 0 64 64" width="30" height="30" aria-hidden="true" style="display:block;overflow:visible">
      <rect x="4" y="8" width="36" height="36" fill="var(--color-accent)" style="mix-blend-mode:multiply"></rect>
      <rect x="17" y="19" width="36" height="36" fill="var(--color-accent-2)" style="mix-blend-mode:multiply"></rect>
      <text x="28.5" y="42" text-anchor="middle" font-family="Source Serif 4, serif" font-weight="600" font-size="30" fill="var(--color-bg)">?</text>
    </svg>`;

function head({ title, description, root }) {
	return `<!DOCTYPE html>
<html lang="en" data-root="${root}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHtml(title)}</title>
${description ? `<meta name="description" content="${escapeHtml(description)}">\n` : ""}<link rel="stylesheet" href="${root}${DS}/styles.css">
<link rel="stylesheet" href="${root}docs/assets/docs.css">
<script src="${root}docs/assets/docs.js" defer></script>
</head>`;
}

function topNav(root) {
	return `<nav class="nav docs-topnav">
  <a class="nav-brand" href="${root}index.html">
    ${LOGO}
    forgo
  </a>
  <a href="${root}index.html">Home</a>
  <a href="${root}docs/index.html" aria-current="page">Docs</a>
  <a href="${root}benchmarks.html">Benchmarks</a>
  <a class="btn btn-secondary" href="${GITHUB}" style="text-decoration:none">${GITHUB_ICON}GitHub</a>
</nav>`;
}

function searchBox(id) {
	return `<div class="docs-search" role="search">
  <label class="docs-visually-hidden" for="${id}">Search the docs</label>
  <input id="${id}" class="input" type="search" placeholder="Search the docs" autocomplete="off" spellcheck="false" data-docs-search aria-controls="${id}-results" aria-expanded="false">
  <kbd class="docs-search-key" aria-hidden="true">/</kbd>
  <div id="${id}-results" class="docs-search-results" role="listbox" hidden></div>
</div>`;
}

function sidebar({ sections, current, fromUrl }) {
	const rel = (u) => relUrl(fromUrl, u);
	const secs = sections
		.map((s) => {
			const active = current && current.section === s;
			const items = s.pages
				.map((p) => `<li><a href="${rel(p.url)}"${p === current ? ' aria-current="page"' : ""}>${inlineTitle(p.nav)}</a></li>`)
				.join("\n      ");
			return `<li class="docs-nav-section${active ? " is-current" : ""}">
    <a class="docs-nav-heading" href="${rel("docs/index.html")}#${s.id}"${active ? ' aria-current="true"' : ""}>${escapeHtml(s.title)}</a>
    <ul>
      ${items}
    </ul>
  </li>`;
		})
		.join("\n  ");
	return `<aside class="docs-sidebar" id="docs-sidebar">
${searchBox("docs-search")}
<button class="docs-menu-toggle btn btn-secondary" type="button" aria-controls="docs-nav" aria-expanded="false">Sections</button>
<nav class="docs-nav" id="docs-nav" aria-label="Documentation">
<a class="docs-nav-index" href="${rel("docs/index.html")}"${current ? "" : ' aria-current="page"'}>All documentation</a>
<ul>
  ${secs}
</ul>
</nav>
</aside>`;
}

function footer(page) {
	const src = page ? ` <a href="${GITHUB_TREE}/${page.source}">Edit this page’s source</a>.` : "";
	return `<footer class="docs-footer">forgo is copyright © 2026 Loren Segal. Go is licensed under the <a href="${GITHUB_TREE}/LICENSE">BSD 3-Clause license</a>, copyright © 2009 The Go Authors.${src}</footer>`;
}

function toc(page) {
	let hs = page.headings.filter((h) => h.level <= 3);
	if (hs.length > 40) hs = hs.filter((h) => h.level === 2);
	if (hs.length < 2) return "";
	const items = hs.map((h) => `<li class="toc-l${h.level}"><a href="#${escapeHtml(h.id)}">${escapeHtml(h.text)}</a></li>`).join("\n    ");
	return `<nav class="docs-toc" aria-label="On this page">
  <p class="docs-toc-title">On this page</p>
  <ul>
    ${items}
  </ul>
</nav>`;
}

function pageHtml(page, { sections, pages }) {
	const root = relUrl(page.url, "index.html").replace(/index\.html$/, "");
	const rel = (u) => relUrl(page.url, u);
	const prev = pages[page.index - 1];
	const next = pages[page.index + 1];
	const pn = (p, dir) =>
		p
			? `<a class="docs-pager-${dir}" href="${rel(p.url)}" rel="${dir}"><span>${dir === "prev" ? "← Previous" : "Next →"}</span>${inlineTitle(p.nav)}</a>`
			: "<span></span>";
	const kindClass = page.goPath ? " docs-body-go" : "";
	return `${head({ title: `${plainTitle(page.title)} — forgo docs`, description: plainTitle(page.description), root })}
<body class="docs">
${topNav(root)}
<div class="docs-layout">
${sidebar({ sections, current: page, fromUrl: page.url })}
<main class="docs-main" id="main">
  <p class="docs-breadcrumb"><a href="${rel("docs/index.html")}">Docs</a> <span aria-hidden="true">/</span> <a href="${rel("docs/index.html")}#${page.section.id}">${escapeHtml(page.section.title)}</a></p>
  <h1 class="docs-title">${inlineTitle(page.title)}</h1>
  ${page.subtitle ? `<p class="docs-subtitle">${escapeHtml(page.subtitle)}</p>\n  ` : ""}${page.description ? `<p class="docs-lede">${inlineTitle(page.description)}</p>\n  ` : ""}<hr class="docs-rule">
  <article class="docs-body${kindClass}">
${page.body}
  </article>
  <nav class="docs-pager" aria-label="Previous and next pages">${pn(prev, "prev")}${pn(next, "next")}</nav>
  ${footer(page)}
</main>
${toc(page)}
</div>
</body>
</html>
`;
}

function indexHtml({ sections, pages }) {
	const url = "docs/index.html";
	const rel = (u) => relUrl(url, u);
	const secs = sections
		.map(
			(s) => `<section class="docs-index-section" id="${s.id}">
  <h2>${escapeHtml(s.title)}</h2>
  ${s.description ? `<p class="docs-index-desc">${escapeHtml(s.description)}</p>` : ""}
  <ul class="docs-index-pages">
    ${s.pages.map((p) => `<li><a href="${rel(p.url)}">${inlineTitle(p.title)}</a>${p.description ? `<span>${inlineTitle(p.description)}</span>` : ""}</li>`).join("\n    ")}
  </ul>
</section>`,
		)
		.join("\n");
	return `${head({ title: "forgo docs — the language reference", description: "Every addition forgo makes to Go — the language features, comptime and macros, GPU shaders, nogc memory, hot reload and the tooling — plus the Go reference documents.", root: "../" })}
<body class="docs docs-index">
${topNav("../")}
<div class="docs-layout">
${sidebar({ sections, current: null, fromUrl: url })}
<main class="docs-main" id="main">
  <p class="docs-kicker">Reference</p>
  <h1 class="docs-title">The forgo documentation</h1>
  <p class="docs-lede">Every addition forgo makes to Go, with the rules and the current limits — ${pages.length} pages in ${sections.length} sections. Search everything from the box on the left (press <kbd>/</kbd>), or browse by section below.</p>
  <hr class="docs-rule">
${secs}
  ${footer(null)}
</main>
</div>
</body>
</html>
`;
}

// The single-page docs.html this site used to publish. Old links keep
// working: the anchor picks the page that now holds that section.
function legacyRedirectHtml(legacy) {
	const map = Object.fromEntries(legacy);
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>forgo docs have moved</title>
<link rel="canonical" href="docs/index.html">
<script>
(function () {
  var map = ${JSON.stringify(map)};
  var id = decodeURIComponent(location.hash.slice(1));
  location.replace(map[id] || "docs/index.html");
})();
</script>
<noscript><meta http-equiv="refresh" content="0; url=docs/index.html"></noscript>
</head>
<body>
<p>The forgo documentation now lives at <a href="docs/index.html">docs/</a>.</p>
</body>
</html>
`;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	const outDir = process.argv[2] ? path.resolve(process.argv[2]) : undefined;
	const { pages, search } = build({ outDir });
	console.log(`built ${pages.length} docs pages, ${search.length} search entries into ${outDir || path.resolve(SITE_DIR, "../_site")}`);
}
