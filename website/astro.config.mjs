import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import { sidebar } from './src/sidebar.mjs';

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
      sidebar,
    }),
  ],
});
