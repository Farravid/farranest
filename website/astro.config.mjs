import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// `base` matches the GitHub Pages project URL. Content links are relative so
// they keep working if the site moves to its own domain.
export default defineConfig({
  site: 'https://farravid.github.io',
  base: '/farranest',
  integrations: [
    starlight({
      title: 'Farranest',
      description: 'The dashboard for your homelab: uptime, machines, containers, updates and backups in one self-hosted place.',
      logo: {
        light: './src/assets/logo-light.svg',
        dark: './src/assets/logo-dark.svg',
        alt: 'Farranest',
      },
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/Farravid/farranest' }],
      editLink: { baseUrl: 'https://github.com/Farravid/farranest/edit/main/website/' },
      customCss: [
        '@fontsource/atkinson-hyperlegible-next/latin-400.css',
        '@fontsource/atkinson-hyperlegible-next/latin-400-italic.css',
        '@fontsource/atkinson-hyperlegible-next/latin-600.css',
        '@fontsource/atkinson-hyperlegible-next/latin-700.css',
        '@fontsource/atkinson-hyperlegible-mono/latin-400.css',
        '@fontsource/atkinson-hyperlegible-mono/latin-700.css',
        './src/styles/theme.css',
      ],
      sidebar: [
        {
          label: 'Start here',
          items: [
            { slug: 'introduction' },
            { slug: 'first-hour' },
            { slug: 'install' },
            { slug: 'add-machines' },
            { slug: 'reverse-proxy' },
            { slug: 'sign-in' },
            { slug: 'configuration' },
            { slug: 'migrate-uptime-kuma' },
            { slug: 'troubleshooting' },
          ],
        },
        {
          label: 'Features',
          items: [
            { slug: 'monitors' },
            { slug: 'notifications' },
            { slug: 'status-page' },
            { slug: 'configuration-as-code' },
            { slug: 'homelab-map' },
            { slug: 'proxmox' },
            { slug: 'backups' },
            { slug: 'tasks' },
            { slug: 'farranest-backup' },
            { slug: 'mcp' },
            { slug: 'mcp-tools' },
            { slug: 'prometheus' },
          ],
        },
        {
          label: 'AI',
          items: [
            { slug: 'ai' },
            { slug: 'local-ai' },
            { slug: 'ai-connections' },
            { slug: 'ai-assistant' },
            { slug: 'ai-agents' },
            { slug: 'ai-watchdog' },
            { slug: 'ai-house-review' },
            { slug: 'ai-skills' },
            { slug: 'ai-outside-tools' },
          ],
        },
        { label: 'How it works', items: [{ slug: 'architecture' }, { slug: 'security' }] },
        {
          label: 'Compare',
          items: [
            { slug: 'compare' },
            { slug: 'compare/uptime-kuma' },
            { slug: 'compare/beszel' },
            { slug: 'compare/wud' },
            { slug: 'compare/diun' },
            { slug: 'compare/watchtower' },
            { slug: 'compare/watchyourlan' },
            { slug: 'compare/backrest' },
            { slug: 'compare/cronicle' },
            { slug: 'compare/scrutiny' },
            { slug: 'compare/dozzle' },
            { slug: 'compare/healthchecks' },
            { slug: 'compare/netalertx' },
            { slug: 'compare/docker-managers' },
            { slug: 'compare/dashboards' },
            { slug: 'compare/similar' },
          ],
        },
        {
          label: 'Project',
          items: [
            { slug: 'contributing' },
            { slug: 'ai-maintenance' },
            { slug: 'support' },
          ],
        },
      ],
    }),
  ],
});
