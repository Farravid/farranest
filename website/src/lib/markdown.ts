import { getCollection, type CollectionEntry } from 'astro:content';
import replaces from '../data/replaces.json';
import { sidebar } from '../sidebar.mjs';

type Page = CollectionEntry<'docs'>;

/** The site's root, with its base and a final slash. */
const root = new URL(import.meta.env.BASE_URL.replace(/\/*$/, '/'), import.meta.env.SITE);

export const site = {
  title: 'Farranest',
  description: 'Self-hosted dashboard for a homelab: uptime, machines, containers, updates and backups.',
  full: new URL('llms-full.txt', root).href,
};

export const markdownURL = (page: Page) => new URL(`${page.id}.md`, root).href;

/** The pages by section, in the order of the sidebar. */
export async function sections() {
  const pages = new Map((await getCollection('docs')).map((p) => [p.id, p]));
  const take = (slug: string) => {
    const page = pages.get(slug);
    if (!page) throw new Error(`the sidebar names a page that does not exist: ${slug}`);
    pages.delete(slug);
    return page;
  };
  const out = [
    { label: 'Overview', pages: [take('index')] },
    ...sidebar.map((s) => ({ label: s.label, pages: s.items.map((i) => take(i.slug)) })),
  ];
  if (pages.size) throw new Error(`pages missing from src/sidebar.mjs, so llms.txt would leave them out: ${[...pages.keys()].join(', ')}`);
  return out;
}

/** A page as Markdown, with absolute links to the Markdown of the others. */
export function markdown(page: Page) {
  const base = new URL(page.id === 'index' ? '' : `${page.id}/`, root);
  const link = (href: string) => {
    const url = new URL(href, base);
    if (url.href.startsWith(root.href) && url.pathname.endsWith('/')) {
      url.pathname = url.pathname === root.pathname ? `${root.pathname}index.md` : `${url.pathname.slice(0, -1)}.md`;
    }
    return url.href;
  };
  // Odd pieces are fenced code, which stays as it is.
  const body = (page.body ?? '')
    .split(/^([ \t]*```[\s\S]*?^[ \t]*```[ \t]*$)/m)
    .map((part, i) => {
      if (i % 2) return part;
      const text = page.filePath?.endsWith('.mdx') ? plain(part, page.id) : part;
      return text.replace(/\]\(([^)\s]+)\)/g, (_, href) => `](${link(href)})`);
    })
    .join('');
  return `# ${page.data.title}\n\n> ${page.data.description}\n\n${body.trim()}\n`;
}

/** Writes the components our .mdx pages use as Markdown. */
function plain(text: string, id: string) {
  const list = replaces.map((r) => `- [${r.name}](${id === 'index' ? 'compare/' : ''}${r.page}/): ${r.does}.`).join('\n');
  const out = text
    .replace(/^import .*\n/gm, '')
    .replace(/<(ul|table)>[\s\S]*?replaces\.map[\s\S]*?<\/\1>/g, list)
    .replace(/<a [^>]*href=\{lightDiagram\}><img [^>]*alt="([^"]*)"[^>]*><\/a>/g, '$1')
    .replace(/<a [^>]*href=\{darkDiagram\}>.*<\/a>\n/g, '')
    .replace(/^Select the diagram to open it.*\n/gm, '')
    .replace(/^<\/?CardGrid>\n/gm, '')
    .replace(/^ *<Card title="([^"]*)">\n([\s\S]*?)^ *<\/Card>\n/gm, (_, title, card) => `### ${title}\n\n${card.replace(/^ +/gm, '')}\n`);
  const left = out.match(/<\/?[A-Z]\w*|\{[a-z][^}]*\}/);
  if (left) throw new Error(`${id}.mdx uses ${left[0]}, which src/lib/markdown.ts does not turn into Markdown`);
  return out;
}
