import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import { docSlug, site } from './url.mjs';

export default defineConfig({
  site: site.origin,
  trailingSlash: 'always',
  integrations: [
    starlight({
      title: 'QuMine Gateway',
      favicon: '/images/portal-icon.png',
      social: [
        { icon: 'github', label: 'GitHub', href: 'https://github.com/qumine/gateway' },
        { icon: 'discord', label: 'QuMine Discord', href: 'https://discord.gg/BaHJGws575' },
      ],
      components: {
        Hero: './src/components/Hero.astro',
        SiteTitle: './src/components/SiteTitle.astro',
      },
      expressiveCode: {
        defaultProps: { overridesByLang: { 'sh,bash,yaml': { wrap: true } } },
      },
      customCss: ['./src/styles/theme.css'],
      sidebar: [
        { label: 'Get started', items: ['quickstart', 'helm', 'routing'] },
        { label: 'Player connections', items: ['hold', 'bedrock', 'voice'] },
        { label: 'Operations', items: ['monitoring', 'troubleshooting'] },
        { label: 'Reference', items: ['reference', 'values', 'changelog'] },
        { label: 'Project', items: ['contributing', 'ci', 'releases', 'security'] },
      ].map(({ label, items }) => ({ label, items: items.map(docSlug) })),
    }),
  ],
});
