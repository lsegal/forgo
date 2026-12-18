// Renders Markdown from stdin to HTML on stdout with the docs site's
// renderer and code highlighter, e.g. to paste into an .html page source:
//   node site/build/md2html.mjs < snippet.md
import { renderMarkdown } from "./lib.mjs";
let src = "";
process.stdin.setEncoding("utf8");
for await (const chunk of process.stdin) src += chunk;
process.stdout.write(renderMarkdown(src));
