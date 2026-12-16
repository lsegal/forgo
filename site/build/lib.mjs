// Library for the forgo docs site generator. build.mjs drives it; the tests
// in this directory exercise it. See site/docs/README.md for the authoring
// guide.

import fs from "node:fs";
import path from "node:path";
import { Marked } from "marked";

const posix = path.posix;

export const GITHUB = "https://github.com/lsegal/forgo";
export const GITHUB_TREE = `${GITHUB}/blob/release-branch.go1.27`;

// ---------- text helpers ----------

const ENTITIES = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " ", mdash: "—", ndash: "–", rarr: "→", larr: "←", hellip: "…", copy: "©", times: "×", middot: "·", rsquo: "’", lsquo: "‘", rdquo: "”", ldquo: "“", le: "≤", ge: "≥", ne: "≠", minus: "−", laquo: "«", raquo: "»" };

export function escapeHtml(s) {
	return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

export function decodeEntities(s) {
	return s.replace(/&(#x[0-9a-f]+|#[0-9]+|[a-z]+);/gi, (m, e) => {
		if (e[0] === "#") {
			const n = e[1] === "x" || e[1] === "X" ? parseInt(e.slice(2), 16) : parseInt(e.slice(1), 10);
			return Number.isFinite(n) ? String.fromCodePoint(n) : m;
		}
		return ENTITIES[e.toLowerCase()] ?? m;
	});
}

// htmlToText flattens an HTML fragment to searchable plain text.
export function htmlToText(html) {
	return decodeEntities(
		html
			.replace(/<(script|style)[\s\S]*?<\/\1>/gi, " ")
			.replace(/<!--[\s\S]*?-->/g, " ")
			.replace(/<[^>]+>/g, " "),
	)
		.replace(/\s+/g, " ")
		.trim();
}

export function slugify(text) {
	return (
		text
			.toLowerCase()
			.replace(/<[^>]+>/g, "")
			.replace(/&[a-z#0-9]+;/g, "")
			.replace(/[^\p{L}\p{N}\s-]/gu, "")
			.trim()
			.replace(/\s+/g, "-")
			.replace(/-+/g, "-") || "section"
	);
}

// inlineTitle renders a front-matter title: plain text where `backticks`
// mark code.
export function inlineTitle(text) {
	return text
		.split("`")
		.map((part, i) => (i % 2 ? `<code>${escapeHtml(part)}</code>` : escapeHtml(part)))
		.join("");
}

export function plainTitle(text) {
	return text.replace(/`/g, "");
}

// ---------- front matter ----------

// parseFrontMatter reads a leading block of `key: value` lines between `---`
// fences. Values are strings; the caller splits lists.
export function parseFrontMatter(src) {
	const m = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?/.exec(src);
	if (!m) return { data: {}, body: src };
	const data = {};
	for (const line of m[1].split(/\r?\n/)) {
		if (!line.trim() || line.trim().startsWith("#")) continue;
		const i = line.indexOf(":");
		if (i < 0) throw new Error(`front matter line without "key:": ${JSON.stringify(line)}`);
		let v = line.slice(i + 1).trim();
		if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) v = v.slice(1, -1);
		data[line.slice(0, i).trim()] = v;
	}
	return { data, body: src.slice(m[0].length) };
}

export function splitList(v) {
	return (v || "")
		.split(",")
		.map((s) => s.trim())
		.filter(Boolean);
}

// ---------- code highlighting ----------

const GO_LANGS = new Set(["go", "fgo", "forgo"]);
const HASH_LANGS = new Set(["sh", "bash", "shell", "console", "powershell", "ps1", "yaml", "toml"]);

// highlight colors code the same way the hand-written blocks of the old
// docs.html did: comments muted, //fgo: directives in the second accent,
// string literals in the accent. It deliberately does no keyword coloring.
export function highlight(code, lang) {
	lang = (lang || "").toLowerCase();
	const go = GO_LANGS.has(lang);
	const hash = HASH_LANGS.has(lang);
	if (!go && !hash && lang !== "json" && lang !== "sql") return escapeHtml(code);
	let out = "";
	let i = 0;
	const span = (style, text) => `<span class="${style}">${escapeHtml(text)}</span>`;
	while (i < code.length) {
		const c = code[i];
		const rest = code.slice(i);
		if ((go && rest.startsWith("//")) || (hash && c === "#" && (i === 0 || /\s/.test(code[i - 1]))) || (lang === "sql" && rest.startsWith("--"))) {
			let end = code.indexOf("\n", i);
			if (end < 0) end = code.length;
			const text = code.slice(i, end);
			out += span(go && text.startsWith("//fgo:") ? "hl-directive" : "hl-comment", text);
			i = end;
			continue;
		}
		if (go && rest.startsWith("/*")) {
			let end = code.indexOf("*/", i + 2);
			end = end < 0 ? code.length : end + 2;
			out += span("hl-comment", code.slice(i, end));
			i = end;
			continue;
		}
		if (c === '"' || (go && (c === "`" || c === "'")) || (lang === "sql" && c === "'")) {
			let j = i + 1;
			while (j < code.length && code[j] !== c && !(c !== "`" && code[j] === "\n")) {
				if (code[j] === "\\" && c !== "`") j++;
				j++;
			}
			j = Math.min(j + 1, code.length);
			out += span("hl-string", code.slice(i, j));
			i = j;
			continue;
		}
		let j = i + 1;
		while (j < code.length && !`"'\`/#-`.includes(code[j])) j++;
		out += escapeHtml(code.slice(i, j));
		i = j;
	}
	return out;
}

// ---------- Markdown ----------

export function renderMarkdown(src) {
	const md = new Marked({ gfm: true });
	md.use({
		renderer: {
			code({ text, lang }) {
				const l = (lang || "").split(/\s/)[0];
				return `<pre class="code"${l ? ` data-lang="${escapeHtml(l)}"` : ""}><code>${highlight(text, l)}</code></pre>\n`;
			},
			heading({ tokens, depth, text }) {
				let inner = this.parser.parseInline(tokens);
				let id;
				// Pandoc/Hugo-style explicit ids: "## Title {#id}".
				const m = /\s*\{#([^}]+)\}\s*$/.exec(inner);
				if (m) {
					id = m[1];
					inner = inner.slice(0, m.index);
				} else {
					id = slugify(text.replace(/\s*\{#[^}]+\}\s*$/, ""));
				}
				return `<h${depth} id="${escapeHtml(id)}">${inner}</h${depth}>\n`;
			},
		},
	});
	return md.parse(src);
}

// ---------- HTML post-processing ----------

const HEADING_RE = /<h([1-6])(\s[^>]*)?>([\s\S]*?)<\/h\1>/gi;

function attr(attrs, name) {
	const m = new RegExp(`\\s${name}\\s*=\\s*"([^"]*)"`, "i").exec(attrs || "");
	return m ? m[1] : null;
}

// collectIds lists every id attribute in an HTML fragment.
export function collectIds(html) {
	const ids = [];
	for (const m of html.matchAll(/\sid\s*=\s*"([^"]+)"/gi)) ids.push(m[1]);
	for (const m of html.matchAll(/<a\s[^>]*\bname\s*=\s*"([^"]+)"/gi)) ids.push(m[1]);
	return ids;
}

// normalizeHeadings demotes nothing but gives every h2/h3 an id (making
// them linkable and searchable) and returns the heading outline.
export function normalizeHeadings(html) {
	const used = new Set(collectIds(html));
	const headings = [];
	const out = html.replace(HEADING_RE, (all, level, attrs = "", inner) => {
		level = Number(level);
		if (level < 2 || level > 4) return all;
		let id = attr(attrs, "id");
		if (!id) {
			const base = slugify(htmlToText(inner));
			id = base;
			for (let n = 2; used.has(id); n++) id = `${base}-${n}`;
			used.add(id);
			attrs = `${attrs} id="${id}"`;
		}
		headings.push({ level, id, html: inner.trim(), text: htmlToText(inner) });
		return `<h${level}${attrs}>${inner}</h${level}>`;
	});
	return { html: out, headings };
}

// searchChunks splits a page body at its h2–h4 headings into search entries.
export function searchChunks(html, maxText = 6000) {
	const chunks = [];
	let last = 0;
	let current = { id: "", heading: "" };
	const push = (end) => {
		const text = htmlToText(html.slice(last, end));
		if (text || current.heading) chunks.push({ ...current, text: text.slice(0, maxText) });
	};
	for (const m of html.matchAll(HEADING_RE)) {
		const level = Number(m[1]);
		if (level < 2 || level > 4) continue;
		push(m.index);
		current = { id: attr(m[2], "id") || "", heading: htmlToText(m[3]) };
		last = m.index + m[0].length;
	}
	push(html.length);
	return chunks;
}

// rewriteLinks resolves links inside a page body:
//   - "#id" for an id that now lives on another page,
//   - the retired "docs.html#id" anchors,
//   - root-relative golang.org paths ("/ref/spec#Foo") from the imported Go
//     documents: to the matching docs page when there is one, else go.dev.
export function rewriteLinks(html, { fromUrl, ownIds, idIndex, legacy = new Map(), goPaths }) {
	const rel = (to) => relUrl(fromUrl, to);
	return html.replace(/(\shref\s*=\s*")([^"]*)(")/gi, (all, pre, href, post) => {
		let out = href;
		if (href.startsWith("#")) {
			const id = decodeURIComponent(href.slice(1));
			if (id && !ownIds.has(id) && legacy.has(id)) {
				const [u, h] = legacy.get(id).split("#");
				out = rel(u) + (h ? "#" + h : "");
			} else if (id && !ownIds.has(id) && idIndex.has(id)) out = rel(idIndex.get(id)) + href;
		} else if (/^(\.\/)?docs\.html(#|$)/.test(href)) {
			const id = href.split("#")[1];
			if (id && legacy.has(id)) {
				const [u, h] = legacy.get(id).split("#");
				out = rel(u) + (h ? "#" + h : "");
			} else out = id && idIndex.has(id) ? rel(idIndex.get(id)) + "#" + id : rel("docs/index.html");
		} else if (href.startsWith("/") && !href.startsWith("//")) {
			const [p, hash] = href.split("#");
			const key = p.replace(/\/$/, "");
			if (goPaths.has(key)) out = rel(goPaths.get(key)) + (hash ? "#" + hash : "");
			else out = "https://go.dev" + href;
		}
		return pre + out + post;
	});
}

// linkGrammar does what go.dev does when it renders the Go spec: in each
// <pre class="ebnf"> block, a production's name gets an id ("#MethodName"
// links point at it) and every use of a production links to its
// definition.
export function linkGrammar(html) {
	const EBNF = /(<pre class="ebnf">)([\s\S]*?)(<\/pre>)/g;
	const defined = new Set();
	for (const m of html.matchAll(EBNF)) for (const d of m[2].matchAll(/^\s*([A-Z][A-Za-z_]*)\s+=/gm)) defined.add(d[1]);
	if (!defined.size) return html;
	const seen = new Set(collectIds(html));
	return html.replace(EBNF, (all, open, body, close) => {
		// Production names at the start of a line become anchors...
		let linked = body.replace(/^([ \t]*)([A-Z][A-Za-z_]*)(\s+=)/gm, (w, lead, name, eq) => {
			if (seen.has(name)) return w;
			seen.add(name);
			return `${lead}<a id="${name}">${name}</a>${eq}`;
		});
		// ...and every other use, in text that isn't already inside a link,
		// links to its definition.
		linked = linked.replace(/(^|<[^>]*>)([^<]*)/g, (m, tag, text) =>
			/^<a\s/i.test(tag) ? m : tag + text.replace(/\b[A-Z][A-Za-z_]*\b/g, (name) => (defined.has(name) ? `<a href="#${name}">${name}</a>` : name)),
		);
		return open + linked + close;
	});
}

// rebaseRelativeLinks points the relative links of a document included from
// elsewhere in the repository (an example's README) at that directory on
// GitHub, since the docs site doesn't publish it.
//
// A page of the site itself (repoDir under site/) is published, so its
// links stay on the site, made relative to fromUrl, the docs page that
// includes it.
export function rebaseRelativeLinks(html, repoDir, fromUrl = "") {
	const onSite = repoDir === "site" || repoDir.startsWith("site/");
	return html.replace(/(\s(?:href|src)\s*=\s*")([^"]*)(")/gi, (all, pre, href, post) => {
		if (!href || /^([a-z][a-z0-9+.-]*:|#|\/)/i.test(href)) return all;
		const target = posix.normalize(posix.join(repoDir, href)).replace(/\/$/, "");
		if (target.startsWith("..")) return all;
		if (onSite && fromUrl) return pre + relUrl(fromUrl, target.slice("site/".length)) + post;
		return pre + `${GITHUB_TREE}/${target}` + post;
	});
}

export function relUrl(fromUrl, toUrl) {
	const r = posix.relative(posix.dirname(fromUrl), toUrl);
	return r || posix.basename(toUrl);
}

// ---------- loading the docs tree ----------

// loadDocs reads site/docs/nav.json and every page source it lists.
export function loadDocs(docsDir) {
	const nav = JSON.parse(fs.readFileSync(path.join(docsDir, "nav.json"), "utf8"));
	if (!Array.isArray(nav.sections) || nav.sections.length === 0) throw new Error("nav.json: no sections");
	const pages = [];
	const seen = new Set();
	const sections = nav.sections.map((sec, si) => {
		if (!sec.title || !Array.isArray(sec.pages) || sec.pages.length === 0) throw new Error(`nav.json: section ${si} needs a title and pages`);
		const section = { title: sec.title, id: sec.id || slugify(sec.title), description: sec.description || "", pages: [] };
		for (const slug of sec.pages) {
			if (seen.has(slug)) throw new Error(`nav.json: ${slug} is listed twice`);
			seen.add(slug);
			const page = loadPage(docsDir, slug);
			page.section = section;
			page.index = pages.length;
			section.pages.push(page);
			pages.push(page);
		}
		return section;
	});
	// Every source file must be listed, so a page can't silently go missing
	// from navigation and search.
	for (const file of listSources(docsDir)) {
		const slug = file.replace(/\.(md|html)$/, "");
		if (!seen.has(slug)) throw new Error(`${file}: not listed in docs/nav.json`);
	}
	return { sections, pages };
}

function listSources(dir, prefix = "") {
	const out = [];
	for (const ent of fs.readdirSync(path.join(dir, prefix), { withFileTypes: true })) {
		const rel = prefix ? `${prefix}/${ent.name}` : ent.name;
		if (ent.isDirectory()) out.push(...listSources(dir, rel));
		else if (/\.(md|html)$/.test(ent.name) && !(prefix === "" && ent.name === "README.md")) out.push(rel);
	}
	return out;
}

// extractSections returns the contents of the <section id="..."> elements
// of an included page, in the order asked for. It lets a docs page show
// parts of a standalone site page (benchmarks.html) without a second copy.
export function extractSections(html, ids, what = "include") {
	return ids
		.map((id) => {
			const m = new RegExp(`<section\\s+id="${id}"[^>]*>([\\s\\S]*?)</section>`).exec(html);
			if (!m) throw new Error(`${what}: the included page has no <section id="${id}">`);
			return m[1].trim();
		})
		.join("\n");
}

function loadPage(docsDir, slug) {
	if (!/^[a-z0-9][a-z0-9-]*(\/[a-z0-9][a-z0-9-]*)*$/.test(slug) || slug === "index" || slug === "search") throw new Error(`nav.json: bad page name ${JSON.stringify(slug)}`);
	let file = null;
	for (const ext of [".md", ".html"]) {
		const f = path.join(docsDir, slug + ext);
		if (fs.existsSync(f)) {
			if (file) throw new Error(`${slug}: both .md and .html sources exist`);
			file = f;
		}
	}
	if (!file) throw new Error(`nav.json lists ${slug}, but there is no docs/${slug}.md or .html`);
	const { data, body } = parseFrontMatter(fs.readFileSync(file, "utf8"));
	if (!data.title) throw new Error(`${slug}: front matter needs a title`);
	let source = file;
	let content = body;
	let kind = path.extname(file).slice(1);
	let intro = "";
	const introKind = kind;
	let goPath = data.gopath || "";
	let includeDir = "";
	if (data.include) {
		// The page body comes from a file elsewhere in the repository, so
		// the imported document stays single-sourced (e.g. doc/go_spec.html,
		// which the upstream sync updates).
		intro = body.trim();
		source = path.resolve(path.dirname(file), data.include);
		content = fs.readFileSync(source, "utf8");
		kind = path.extname(source).slice(1);
		const header = /^<!--(\{[\s\S]*?\})-->\s*/.exec(content);
		if (header) {
			const meta = JSON.parse(header[1]);
			goPath ||= meta.Path || "";
			data.subtitle ||= meta.Subtitle || "";
			content = content.slice(header[0].length);
		}
		if (kind === "md") content = parseFrontMatter(content).body.replace(/^\s*# .*\n/, "");
		if (data.sections) content = extractSections(content, splitList(data.sections), slug);
		includeDir = path.relative(path.resolve(docsDir, "../.."), path.dirname(source)).split(path.sep).join("/");
	}
	return {
		slug,
		url: `docs/${slug}.html`,
		title: data.title,
		nav: data.nav || data.title,
		description: data.description || "",
		subtitle: data.subtitle || "",
		legacy: splitList(data.legacy),
		goPath,
		includeDir,
		intro,
		introKind,
		kind,
		source: path.relative(path.resolve(docsDir, "../.."), source).split(path.sep).join("/"),
		content,
	};
}
