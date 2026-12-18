// Tests for the docs site generator: `npm test` from site/.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { SITE_DIR, build } from "./build.mjs";
import {
	collectIds,
	extractSections,
	highlight,
	htmlToText,
	inlineTitle,
	linkGrammar,
	normalizeHeadings,
	parseFrontMatter,
	rebaseRelativeLinks,
	renderMarkdown,
	rewriteLinks,
	searchChunks,
	slugify,
} from "./lib.mjs";

const tmp = (name) => fs.mkdtempSync(path.join(os.tmpdir(), `forgo-site-${name}-`));

// Every anchor the old single-page site/docs.html published. Links to them
// must keep working through the generated docs.html redirect.
const OLD_DOCS_ANCHORS = (
	"install files gpu gpu-kernel gpu-helpers gpu-shared gpu-pipeline gpu-backends gpu-subset try throw with " +
	"with-nogc postfix structargs enum comptime macros packages json consts embedded embedded-call " +
	"embedded-errors embedded-pieces embedded-sql embedded-editors hotreload how-it-works changing-types " +
	"limits plugins plugin-rules plugin-process-state plugin-limits nogc nogc-roots nogc-handoff nogc-tags " +
	"nogc-compiler nogc-strings nogc-example nogc-bench nogc-limits editors versioning building"
).split(" ");

// ---------- the real site ----------

const out = tmp("out");
const site = build({ outDir: out });
const read = (u) => fs.readFileSync(path.join(out, u), "utf8");

test("every page in nav.json is generated with navigation and prev/next links", () => {
	assert.ok(site.pages.length >= 20);
	for (const [i, page] of site.pages.entries()) {
		const html = read(page.url);
		assert.match(html, /<aside class="docs-sidebar"/, page.url);
		assert.match(html, /<a href="[^"]+" aria-current="page">/, `${page.url}: current page marked`);
		assert.match(html, new RegExp(`class="docs-nav-section is-current"[\\s\\S]*?aria-current="page"`), `${page.url}: current section marked`);
		if (i > 0) assert.match(html, /rel="prev"/, page.url);
		if (i < site.pages.length - 1) assert.match(html, /rel="next"/, page.url);
	}
});

test("the docs index lists every section and page", () => {
	const html = read("docs/index.html");
	for (const s of site.sections) {
		assert.ok(html.includes(`id="${s.id}"`), s.id);
		for (const p of s.pages) assert.ok(html.includes(`href="${path.posix.relative("docs", p.url)}"`), p.url);
	}
});

test("the search index covers every page, title and heading", () => {
	const index = JSON.parse(read("docs/search-index.json"));
	for (const page of site.pages) {
		const entries = index.filter((e) => e.u.split("#")[0] === page.url);
		assert.ok(entries.length > 0, `${page.url} is searchable`);
		for (const h of page.headings.filter((h) => h.level <= 3)) {
			assert.ok(entries.some((e) => e.u === `${page.url}#${h.id}`), `${page.url}#${h.id} is searchable`);
		}
	}
});

test("search finds pages by title, heading and body text", () => {
	const index = JSON.parse(read("docs/search-index.json"));
	const { rank } = loadSearch();
	const top = (q) => Array.from(rank(index, q, 5), (e) => e.u);
	assert.equal(top("hot reload")[0].split("#")[0], "docs/runtime/hot-reload.html");
	assert.ok(top("gpu backends").some((u) => u === "docs/runtime/gpu.html#gpu-backends"));
	assert.ok(top("happens before").some((u) => u.startsWith("docs/reference/memory-model.html")));
	assert.deepEqual(top("zzzz-not-a-word"), []);
});

test("old docs.html anchors redirect to the page that holds them", () => {
	const html = read("docs.html");
	const map = JSON.parse(/var map = (\{.*\});/.exec(html)[1]);
	for (const id of OLD_DOCS_ANCHORS) {
		assert.ok(map[id], `docs.html#${id} has a target`);
		const [u, hash] = map[id].split("#");
		assert.ok(fs.existsSync(path.join(out, u)), `${map[id]} exists`);
		if (hash) assert.ok(collectIds(read(u)).includes(hash), `${map[id]} has the anchor`);
	}
});

test("every relative link and anchor in the built site resolves", () => {
	const files = [...site.pages.map((p) => p.url), "docs/index.html", "index.html", "benchmarks.html"];
	const ids = new Map();
	const idsOf = (u) => {
		if (!ids.has(u)) ids.set(u, new Set(collectIds(read(u))));
		return ids.get(u);
	};
	const broken = [];
	for (const f of files) {
		const html = read(f);
		for (const m of html.matchAll(/\s(?:href|src)="([^"]*)"/g)) {
			const href = m[1];
			if (/^([a-z][a-z0-9+.-]*:|\/\/)/i.test(href) || href === "") continue;
			const [p, hash] = href.split("#");
			const target = p ? path.posix.normalize(path.posix.join(path.posix.dirname(f), p)) : f;
			if (!fs.existsSync(path.join(out, target))) {
				broken.push(`${f}: ${href}`);
				continue;
			}
			if (hash && target.endsWith(".html") && !idsOf(target).has(decodeURIComponent(hash))) broken.push(`${f}: ${href} (no anchor)`);
		}
	}
	assert.deepEqual(broken, []);
});

test("imported Go documents link to their docs pages or to go.dev", () => {
	const mem = read("docs/reference/memory-model.html");
	assert.match(mem, /href="spec\.html#/);
	assert.match(mem, /href="https:\/\/go\.dev\/pkg\/sync\/"/);
	assert.doesNotMatch(mem, /href="\/(?!\/)/);
});

test("build inputs are not published", () => {
	for (const f of ["build", "node_modules", "package.json", "docs/nav.json", "docs/start/install.html.md"]) {
		assert.ok(!fs.existsSync(path.join(out, f)), f);
	}
	assert.ok(fs.existsSync(path.join(out, "index.html")));
	assert.ok(fs.existsSync(path.join(out, "_ds")));
	assert.ok(fs.existsSync(path.join(out, "docs/assets/docs.js")));
});

// ---------- authoring ----------

function scratchSite(files) {
	const dir = tmp("src");
	fs.cpSync(path.join(SITE_DIR, "build"), path.join(dir, "build"), { recursive: true });
	for (const [f, content] of Object.entries(files)) {
		fs.mkdirSync(path.dirname(path.join(dir, f)), { recursive: true });
		fs.writeFileSync(path.join(dir, f), content);
	}
	return dir;
}

test("adding a page takes a source file and a nav.json entry", () => {
	const dir = scratchSite({
		"docs/nav.json": JSON.stringify({ sections: [{ title: "Guides", pages: ["guides/first", "guides/second"] }] }),
		"docs/guides/first.md": "---\ntitle: First `page`\ndescription: The first one.\n---\nHello.\n\n## Part two\n\nUnique-word-xyzzy.\n",
		"docs/guides/second.html": "---\ntitle: Second\n---\n<p>See <a href=\"#part-two\">part two</a>.</p>\n",
	});
	const o = tmp("scratch-out");
	const r = build({ siteDir: dir, outDir: o });
	assert.equal(r.pages.length, 2);
	const first = fs.readFileSync(path.join(o, "docs/guides/first.html"), "utf8");
	assert.match(first, /<h1 class="docs-title">First <code>page<\/code><\/h1>/);
	assert.match(first, /<h2 id="part-two">Part two<\/h2>/);
	assert.match(first, /href="second\.html" rel="next"/);
	const second = fs.readFileSync(path.join(o, "docs/guides/second.html"), "utf8");
	assert.match(second, /href="first\.html#part-two"/, "anchor on another page is resolved");
	const index = JSON.parse(fs.readFileSync(path.join(o, "docs/search-index.json"), "utf8"));
	assert.ok(index.some((e) => e.u === "docs/guides/first.html#part-two" && e.x.includes("Unique-word-xyzzy")));
	assert.match(fs.readFileSync(path.join(o, "docs/index.html"), "utf8"), /href="guides\/second\.html"/);
});

test("a page source missing from nav.json, or a listed page with no source, fails the build", () => {
	const unlisted = scratchSite({
		"docs/nav.json": JSON.stringify({ sections: [{ title: "A", pages: ["a/one"] }] }),
		"docs/a/one.md": "---\ntitle: One\n---\nx\n",
		"docs/a/two.md": "---\ntitle: Two\n---\nx\n",
	});
	assert.throws(() => build({ siteDir: unlisted, outDir: tmp("x") }), /a\/two\.md: not listed in docs\/nav\.json/);
	const missing = scratchSite({ "docs/nav.json": JSON.stringify({ sections: [{ title: "A", pages: ["a/none"] }] }) });
	assert.throws(() => build({ siteDir: missing, outDir: tmp("x") }), /no docs\/a\/none\.md or \.html/);
	const untitled = scratchSite({
		"docs/nav.json": JSON.stringify({ sections: [{ title: "A", pages: ["a/one"] }] }),
		"docs/a/one.md": "x\n",
	});
	assert.throws(() => build({ siteDir: untitled, outDir: tmp("x") }), /needs a title/);
});

// ---------- library ----------

test("parseFrontMatter", () => {
	assert.deepEqual(parseFrontMatter("---\ntitle: `?` — errors\nlegacy: a, b\n---\nbody\n"), { data: { title: "`?` — errors", legacy: "a, b" }, body: "body\n" });
	assert.deepEqual(parseFrontMatter("no front matter"), { data: {}, body: "no front matter" });
});

test("highlight marks comments, directives and strings like the old hand-written blocks", () => {
	assert.equal(
		highlight('//fgo:comptime\nfunc f() string { return "a<b" } // done', "go"),
		'<span class="hl-directive">//fgo:comptime</span>\nfunc f() string { return <span class="hl-string">&quot;a&lt;b&quot;</span> } <span class="hl-comment">// done</span>',
	);
	assert.equal(highlight("x := 2 / 3", "go"), "x := 2 / 3");
	assert.equal(highlight("forgo run . # comment", "sh"), 'forgo run . <span class="hl-comment"># comment</span>');
	assert.equal(highlight("<b>", "text"), "&lt;b&gt;");
});

test("renderMarkdown gives headings ids, honoring {#id}", () => {
	const html = renderMarkdown("## Hello `world`\n\n## Intro {#intro}\n\n```go\n// c\n```\n");
	assert.match(html, /<h2 id="hello-world">Hello <code>world<\/code><\/h2>/);
	assert.match(html, /<h2 id="intro">Intro<\/h2>/);
	assert.match(html, /<pre class="code" data-lang="go"><code><span class="hl-comment">\/\/ c<\/span><\/code><\/pre>/);
});

test("normalizeHeadings adds missing ids without clashing", () => {
	const { html, headings } = normalizeHeadings('<h2 id="a">A</h2><h2>A</h2><h3>Sub &amp; more</h3>');
	assert.equal(html, '<h2 id="a">A</h2><h2 id="a-2">A</h2><h3 id="sub-more">Sub &amp; more</h3>');
	assert.deepEqual(headings.map((h) => h.id), ["a", "a-2", "sub-more"]);
});

test("searchChunks splits at headings", () => {
	const chunks = searchChunks('<p>intro</p><h2 id="x">X</h2><p>one &amp; two</p>');
	assert.deepEqual(chunks, [
		{ id: "", heading: "", text: "intro" },
		{ id: "x", heading: "X", text: "one & two" },
	]);
});

test("rewriteLinks resolves moved anchors, old docs.html links and Go site paths", () => {
	const idIndex = new Map([["gpu-kernel", "docs/runtime/gpu.html"]]);
	const legacy = new Map([["try", "docs/language/try.html"]]);
	const goPaths = new Map([["/ref/spec", "docs/reference/spec.html"]]);
	const html = rewriteLinks(
		'<a href="#gpu-kernel"></a><a href="#own"></a><a href="docs.html#try"></a><a href="/ref/spec#Types"></a><a href="/pkg/fmt/"></a><a href="https://x.y/"></a>',
		{ fromUrl: "docs/language/with.html", ownIds: new Set(["own"]), idIndex, legacy, goPaths },
	);
	assert.equal(
		html,
		'<a href="../runtime/gpu.html#gpu-kernel"></a><a href="#own"></a><a href="try.html"></a><a href="../reference/spec.html#Types"></a><a href="https://go.dev/pkg/fmt/"></a><a href="https://x.y/"></a>',
	);
});

test("linkGrammar gives EBNF productions ids and links their uses", () => {
	assert.equal(
		linkGrammar('<pre class="ebnf">\nMethodDecl = "func" MethodName .\nMethodName     = identifier .\n</pre>'),
		'<pre class="ebnf">\n<a id="MethodDecl">MethodDecl</a> = "func" <a href="#MethodName">MethodName</a> .\n<a id="MethodName">MethodName</a>     = identifier .\n</pre>',
	);
});

test("rebaseRelativeLinks points an included README's relative links at GitHub", () => {
	assert.equal(
		rebaseRelativeLinks('<a href="../mandelbrot">m</a><a href="#x">x</a><a href="bench.sh">b</a>', "examples/nogcbench"),
		'<a href="https://github.com/lsegal/forgo/blob/release-branch.go1.28/examples/mandelbrot">m</a><a href="#x">x</a><a href="https://github.com/lsegal/forgo/blob/release-branch.go1.28/examples/nogcbench/bench.sh">b</a>',
	);
});

test("rebaseRelativeLinks keeps an included site page's links on the site", () => {
	assert.equal(
		rebaseRelativeLinks('<a href="index.html#performance">p</a><a href="docs/runtime/nogc.html">n</a><a href="#x">x</a>', "site", "docs/runtime/benchmarks.html"),
		'<a href="../../index.html#performance">p</a><a href="nogc.html">n</a><a href="#x">x</a>',
	);
});

test("extractSections takes the named sections of an included page, in order", () => {
	const page = '<header>h</header><section id="a" style="x"><p>A</p></section><section id="b"><p>B</p></section>';
	assert.equal(extractSections(page, ["b", "a"]), "<p>B</p>\n<p>A</p>");
	assert.throws(() => extractSections(page, ["c"]), /no <section id="c">/);
});

// The benchmark results render once (bench/report writes the same region
// into benchmarks.html and the front page), and the docs page is built from
// benchmarks.html, so the three cannot drift.
const benchRegion = (html, file) => {
	const m = /<!-- bench:results -->([\s\S]*?)<!-- \/bench:results -->/.exec(html);
	assert.ok(m, `${file} has a bench:results region`);
	return m[1].trim();
};

test("the front page shows the benchmark results under a Performance header", () => {
	const front = read("index.html");
	const results = benchRegion(read("benchmarks.html"), "benchmarks.html");
	assert.match(front, /<section id="performance"[\s\S]*?<h2[^>]*>Performance<\/h2>[\s\S]*?<!-- bench:results -->/);
	assert.equal(benchRegion(front, "index.html"), results, "index.html shows what benchmarks.html shows");
	assert.match(front, /href="#performance"/, "the front page links to its Performance section");
});

test("the benchmarks are a docs page in the sidebar and the search index", () => {
	const page = site.pages.find((p) => p.url === "docs/runtime/benchmarks.html");
	assert.ok(page, "docs/runtime/benchmarks.html is in nav.json");
	const html = read(page.url);
	const standalone = read("benchmarks.html");
	const results = benchRegion(standalone, "benchmarks.html");
	if (/<svg/.test(results)) {
		const charts = results.match(/<svg[\s\S]*?<\/svg>/g);
		for (const svg of charts) assert.ok(html.includes(svg), "the docs page has benchmarks.html's charts");
	}
	assert.ok(html.includes(extractSections(standalone, ["methodology"]).slice(-200)), "the docs page has the methodology");
	for (const p of site.pages) {
		assert.ok(read(p.url).includes(`href="${path.posix.relative(path.posix.dirname(p.url), page.url)}"`), `${p.url} sidebar links to the benchmarks`);
	}
	const index = JSON.parse(read("docs/search-index.json"));
	const { rank } = loadSearch();
	assert.equal(rank(index, "benchmarks rust", 1)[0].u.split("#")[0], page.url);
	assert.ok(rank(index, "methodology", 5).some((e) => e.u.startsWith(page.url)));
});

test("pages that make performance claims link to the benchmarks", () => {
	const links = {
		"index.html": "docs/runtime/benchmarks.html",
		"docs/runtime/nogc.html": "benchmarks.html",
		"docs/examples/nogc-benchmarks.html": "../runtime/benchmarks.html",
		"benchmarks.html": "docs/runtime/benchmarks.html",
	};
	for (const [u, href] of Object.entries(links)) assert.ok(read(u).includes(`href="${href}`), `${u} links to ${href}`);
});

test("text helpers", () => {
	assert.equal(slugify("`with` — close it!"), "with-close-it");
	assert.equal(inlineTitle("a `<b>` c"), "a <code>&lt;b&gt;</code> c");
	assert.equal(htmlToText("<p>a&nbsp;<b>b</b> &lt;c&gt;</p>"), "a b <c>");
});

test("search ranks heading matches above body matches and requires every word", () => {
	const { rank, snippet } = loadSearch();
	const index = [
		{ p: "Page A", s: "S", h: "", u: "a", x: "mentions widgets once" },
		{ p: "Page B", s: "S", h: "Widgets", u: "b#w", x: "all about widgets and gadgets" },
		{ p: "Page C", s: "S", h: "Other", u: "c", x: "gadgets only" },
	];
	const urls = (q) => Array.from(rank(index, q), (e) => e.u);
	assert.deepEqual(urls("widgets"), ["b#w", "a"]);
	assert.deepEqual(urls("widgets gadgets"), ["b#w"]);
	assert.deepEqual(urls("  "), []);
	assert.equal(snippet("x".repeat(100) + " needle " + "y".repeat(300), "needle").startsWith("…"), true);
});

function loadSearch() {
	const ctx = { globalThis: {} };
	ctx.globalThis = ctx;
	vm.runInNewContext(fs.readFileSync(path.join(SITE_DIR, "build/assets/docs.js"), "utf8"), ctx);
	return ctx.ForgoDocsSearch;
}
