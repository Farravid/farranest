import type { APIRoute } from 'astro';
import { markdown, markdownURL, sections } from '../lib/markdown';

export const GET: APIRoute = async () => {
  const pages = (await sections()).flatMap((s) => s.pages);
  return new Response(pages.map((p) => `<!-- ${markdownURL(p)} -->\n\n${markdown(p)}`).join('\n'));
};
