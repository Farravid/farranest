import type { APIRoute } from 'astro';
import { getCollection } from 'astro:content';
import { markdown } from '../lib/markdown';

export const getStaticPaths = async () =>
  (await getCollection('docs')).map((page) => ({ params: { slug: page.id }, props: { page } }));

export const GET: APIRoute = ({ props }) => new Response(markdown(props.page));
