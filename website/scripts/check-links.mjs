// Checks, without network, that every own page, anchor and relative path linked
// from the built site and from the repository's Markdown exists, and every page
// of the site that the code links to.
// Run after `npm run build`, from website/: node scripts/check-links.mjs
import { execFileSync } from 'node:child_process';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';

const REPO = resolve(import.meta.dirname, '../..');
const DIST = join(REPO, 'website/dist');
const HOST = 'https://farravid.github.io';
const BASE = '/farranest/';
const bad = new Map();
let checked = 0;

const read = (f) => readFileSync(f, 'utf8');
const all = (text, re) => [...text.matchAll(re)].map((m) => m.slice(1).find((g) => g !== undefined));
const ENTITIES = { '&#38;': '&', '&amp;': '&', '&#39;': "'", '&quot;': '"' };
const unescapeHtml = (s) => s.replace(/&(?:#38|amp|#39|quot);/g, (e) => ENTITIES[e]);
const fail = (link, source) => bad.set(link, (bad.get(link) ?? new Set()).add(source));
const isFile = (f) => existsSync(f) && statSync(f).isFile();

const cache = new Map();
const cached = (f, make) => cache.get(f) ?? cache.set(f, make()).get(f);
const htmlIds = (text) => all(text, /\s(?:id|name)=(?:"([^"]+)"|'([^']+)'|([^\s"'>]+))/g).map(unescapeHtml);
const prose = (md) => md.replace(/^( *)(`{3,}|~{3,})[^\n]*\n[\s\S]*?^ *\2[`~]*[ \t]*$/gm, '');

// The ids GitHub gives to headings, plus the ones written as HTML.
function markdownIds(f) {
  const text = prose(read(f));
  const seen = new Map();
  const ids = all(text, /^ {0,3}#{1,6}[ \t]+(.+?)[ \t]*#*$/gm).map((h) => {
    const slug = h.replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1').split(/<[^>]+>/).join('').toLowerCase()
      .replace(/[^\p{L}\p{N}\p{M}_\- ]/gu, '').replaceAll(' ', '-');
    const n = seen.get(slug) ?? 0;
    seen.set(slug, n + 1);
    return n ? `${slug}-${n}` : slug;
  });
  return new Set([...ids, ...htmlIds(text)]);
}

function checkSite(url, source) {
  checked++;
  const path = decodeURIComponent(url.pathname);
  let f = path.startsWith(BASE) ? join(DIST, path.slice(BASE.length)) : '';
  if (f && existsSync(f) && statSync(f).isDirectory()) f = join(f, 'index.html');
  if (!f || !isFile(f)) return fail(url.href, source);
  const anchor = decodeURIComponent(url.hash.slice(1));
  if (anchor && f.endsWith('.html') && !cached(f, () => new Set(htmlIds(read(f)))).has(anchor)) fail(url.href, source);
}

function checkFile(link, from) {
  checked++;
  const [path, anchor] = decodeURIComponent(link).split('#');
  const clean = path.split('?')[0];
  const f = !clean ? from : clean.startsWith('/') ? join(REPO, clean) : resolve(dirname(from), clean);
  const source = relative(REPO, from);
  if (!existsSync(f)) fail(link, source);
  else if (anchor && f.endsWith('.md') && !cached(f, () => markdownIds(f)).has(anchor)) fail(link, source);
}

if (!isFile(join(DIST, 'index.html'))) {
  console.error('website/dist is missing: run `npm run build` first.');
  process.exit(1);
}

for (const name of readdirSync(DIST, { recursive: true })) {
  const f = join(DIST, name);
  const html = name.endsWith('.html');
  if (!html && !/\.(md|txt)$/.test(name)) continue;
  const base = `${HOST}${BASE}${name.replace(/(^|\/)index\.html$/, '$1')}`;
  const text = read(f);
  const links = html
    // The 404 page's canonical address is not a page of the site.
    ? all(name === '404.html' ? text.replace(/<link rel="canonical"[^>]*>|<meta property="og:url"[^>]*>/g, '') : text, /\s(?:href|src)=(?:"([^"]*)"|'([^']*)')/g)
    : all(prose(text), /\]\(<?([^)\s>]+)>?[^)]*\)/g);
  for (const link of links) {
    const url = URL.parse(unescapeHtml(link), base);
    if (url?.origin === HOST) checkSite(url, `website/dist/${name}`);
  }
}

// The exam and bench cases are data for the AI agents, not documentation.
const tracked = execFileSync('git', ['ls-files', '-z', '--', '*.md', ':!website', ':!**/cases/**'], { cwd: REPO, encoding: 'utf8' });
for (const name of tracked.split('\0').filter(Boolean)) {
  const f = join(REPO, name);
  if (!isFile(f)) continue;
  const text = prose(read(f)).replace(/(`+)[^`\n]+\1/g, '');
  const links = [
    ...all(text, /\]\(<?([^)\s>]+)>?[^)]*\)/g),
    ...all(text, /^ {0,3}\[[^\]]+\]:\s+<?([^\s>]+)/gm),
    ...all(text, /<(https?:[^>\s]+)>/g),
    ...all(text, /\s(?:href|src)="([^"]+)"/g),
    ...all(text, /\ssrcset="([^"]+)"/g).flatMap((s) => s.split(',').map((x) => x.trim().split(/\s+/)[0])),
  ];
  for (const link of links.map(unescapeHtml)) {
    if (!/^[a-z][a-z\d+.-]*:/i.test(link)) checkFile(link, f);
    else {
      const url = URL.parse(link);
      if (url?.origin === HOST) checkSite(url, name);
    }
  }
}

const code = execFileSync('git', ['grep', '-IoE', `${HOST}[^][ "'\`<>()]*`, '--', ':!*.md', ':!website', ':!**/cases/**', ':!internal/exam', ':!internal/bench'], { cwd: REPO, encoding: 'utf8' });
for (const line of code.trim().split('\n')) {
  const at = line.indexOf(':');
  checkSite(new URL(line.slice(at + 1).replace(/[.,;:]+$/, '')), line.slice(0, at));
}

for (const [link, sources] of [...bad].sort()) {
  console.error(`broken: ${link}\n  in ${[...sources].slice(0, 5).join(', ')}${sources.size > 5 ? ` and ${sources.size - 5} more` : ''}`);
}
console.log(`${checked} links checked, ${bad.size} broken`);
process.exit(bad.size ? 1 : 0);
