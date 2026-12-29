import type { APIRoute } from 'astro';
import { markdownURL, sections, site } from '../lib/markdown';

export const GET: APIRoute = async () => {
  const lists = (await sections()).map(
    ({ label, pages }) => `## ${label}\n\n${pages.map((p) => `- [${p.data.title}](${markdownURL(p)}): ${p.data.description}`).join('\n')}`,
  );
  const intro = `Each link is the Markdown of one page. [llms-full.txt](${site.full}) has all of them in one file.`;
  return new Response(`# ${site.title}\n\n> ${site.description}\n\n${intro}\n\n${lists.join('\n\n')}\n`);
};
