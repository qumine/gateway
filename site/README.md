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

Open the printed URL for the landing page and follow **Route your first server** to `/docs/`. Use `npm run dev` to work on the theme. Restart the dev command after editing imported Markdown.

## Where to edit

- Write user guides in [docs/](../docs/quickstart.md). The [Helm guide](../docs/helm.md) lives there too. The repository and chart READMEs link readers to these guides.
- Keep defaults in [values.yaml](../charts/gateway/values.yaml) and downloadable examples in `config/samples/`. The site reads the changelog, contribution and security policies from the repository root.
- The homepage uses [index.md](src/content/docs/index.md) and [Hero.astro](src/components/Hero.astro). Its address switcher reads the two YAML documents in the [routing guide](../docs/routing.md#add-one-route-per-world). Keep both routes in one `kubectl` heredoc with a `---` separator.
- The README, Helm chart, site header and favicon share [one logo](../docs/assets/logo.png).

[guides.mjs](guides.mjs) loads the original files into Starlight and resolves links for Pages. [prepare.mjs](prepare.mjs) copies the public images and downloads. Only the landing page has a Markdown file under `site/src/content/`.

To add a guide, register its source, slug and navigation label in `guides.mjs`, then add the slug to the [sidebar](astro.config.mjs). The build checks the generated pages and the documentation links in both READMEs.

## Publish

1. Once the repository is public, open **Settings → Pages** and select **GitHub Actions** as the build source. Keep the `github-pages` environment restricted to `main`.
2. Set **Custom domain** to `gateway.qumine.io` and save it. GitHub [manages custom domains in Pages settings](https://docs.github.com/en/pages/configuring-a-custom-domain-for-your-github-pages-site/managing-a-custom-domain-for-your-github-pages-site) for Actions deployments.
3. In the DNS zone for `qumine.io`, create a `CNAME` record named `gateway` pointing to `qumine.github.io`. Leave paths out of DNS. Enable **Enforce HTTPS** in Pages once the certificate is ready.
4. From **Actions → Documentation**, run the [workflow](../.github/workflows/pages.yml) on `main`. Future changes to the listed inputs deploy automatically.
5. Verify the landing page at `/`, the quickstart at `/docs/`, and a direct visit to `/docs/reference/`. Try search and download the Helm values.

Pull requests and private repository builds check the generated HTML without uploading a Pages artifact. The deploy job receives only Pages and OIDC write permissions. It publishes `site/dist/` independently of Gateway releases.

## Landing page artwork

The two worlds are rendered in Blender Cycles for daylight and dusk. Block materials use [Vanilla Normals Renewed by Poudingue](https://github.com/Poudingue/Vanilla-Normals-Renewed) and the [CC0 16×16 Block Texture Set by ARoachIFoundOnMyPillow](https://opengameart.org/content/16x16-block-texture-set). The site contains the rendered scenes only.
