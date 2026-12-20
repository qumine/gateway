# Gateway documentation

Astro and Starlight build the [Gateway homepage](https://gateway.qumine.io/) and [documentation](https://gateway.qumine.io/docs/) as one GitHub Pages site. Search, styles, diagrams, screenshots and sample downloads are served with the site.

## Build locally

Use Node.js 26. From the repository root, run the following commands.

```sh
cd site
npm ci --ignore-scripts
npm run build
npm run preview
```

Open the printed URL for the landing page and follow **Read the docs** to `/docs/`. Use `npm run dev` to work on the theme. Restart the dev command after editing imported Markdown.

The homepage lives in [index.md](src/content/docs/index.md) and [Hero.astro](src/components/Hero.astro). [prepare.mjs](prepare.mjs) converts the repository guides to site pages, preserves their GitHub edit links and copies the three YAML downloads and screenshots. Edit the original guides instead of the generated files. To add a guide, add its source and slug to `prepare.mjs` and list the slug in the [sidebar](astro.config.mjs).

## Publish

1. Once the repository is public, open **Settings → Pages** and select **GitHub Actions** as the build source. Keep the `github-pages` environment restricted to `main`.
2. Set **Custom domain** to `gateway.qumine.io` and save it. GitHub [manages custom domains in Pages settings](https://docs.github.com/en/pages/configuring-a-custom-domain-for-your-github-pages-site/managing-a-custom-domain-for-your-github-pages-site) for Actions deployments.
3. In the DNS zone for `qumine.io`, create a `CNAME` record named `gateway` pointing to `qumine.github.io`. Leave paths out of DNS. Enable **Enforce HTTPS** in Pages once the certificate is ready.
4. From **Actions → Documentation**, run the [workflow](../.github/workflows/pages.yml) on `main`. Future changes to the listed inputs deploy automatically.
5. Verify the landing page at `/`, the quickstart at `/docs/`, and a direct visit to `/docs/reference/`. Try search and download the Helm values.

Pull requests and private repository builds check the generated HTML without uploading a Pages artifact. The deploy job receives only Pages and OIDC write permissions. It publishes `site/dist/` independently of Gateway releases.
