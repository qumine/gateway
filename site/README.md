# Gateway documentation

Astro and Starlight build the [Gateway homepage](https://gateway.qumine.io/) and [documentation](https://gateway.qumine.io/docs/) as one GitHub Pages site. Search, styles, artwork and sample downloads are served with the site.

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
- The README and Helm chart use the [full portal logo](../docs/assets/logo.png). The site header and favicon use a [compact render](../docs/assets/portal-icon.png) with a closer, more frontal view.

[guides.mjs](guides.mjs) loads the original files into Starlight and resolves links for Pages. [prepare.mjs](prepare.mjs) copies the public images and downloads. Only the landing page has a Markdown file under `site/src/content/`.

To add a guide, register its source, slug and navigation label and description in `guides.mjs`, then add the slug to [its section](navigation.mjs). The first page in each section is its tab destination. Starlight uses that order for the sidebar and previous/next links. [Helm help](values.mjs) is checked against the chart defaults during the build. The build checks the generated pages and the documentation links in both READMEs.

## Publish

The `Docs` check in [Pull Request](../.github/workflows/pull-request.yml) verifies the generated HTML and links. On `main`, [Dev Release](../.github/workflows/dev-release.yml) deploys `site/dist/` to [gateway.qumine.io](https://gateway.qumine.io/) through GitHub Pages. Documentation updates ship independently of Gateway releases.

## Analytics

[analytics.mjs](analytics.mjs) adds our self-hosted [Plausible](https://plausible.io/data-policy) to every page. It counts page views and outbound link clicks without cookies. The script loads only on `gateway.qumine.io`, so local builds send nothing.

## Artwork

The logos and the daylight and dusk worlds are rendered in Blender Cycles. Block materials use [Vanilla Normals Renewed by Poudingue](https://github.com/Poudingue/Vanilla-Normals-Renewed) and the [CC0 16×16 Block Texture Set by ARoachIFoundOnMyPillow](https://opengameart.org/content/16x16-block-texture-set). The site contains the rendered scenes only.
