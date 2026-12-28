# Gateway documentation

Astro and Starlight build the [Gateway homepage](https://gateway.qumine.io/) and [documentation](https://gateway.qumine.io/docs/) as one GitHub Pages site.

## Build locally

Use Node.js 26 and start from the repository root.

```sh
cd site
npm ci --ignore-scripts
npm run build
npm run preview
```

Open the printed URL. The build also checks headings, links and anchors on the generated pages and the site links in both READMEs. Use `npm run dev` to work on the theme, and restart it after editing imported Markdown.

## Where to edit

| Content | Source |
| --- | --- |
| Guides and reference | [docs/](../docs/quickstart.md) |
| Changelog, contributing and security pages | Repository root |
| Helm values page | Help text in [values.mjs](values.mjs), defaults from [values.yaml](../charts/gateway/values.yaml). The build fails if they don't match. |
| Downloads | [values.yaml](../charts/gateway/values.yaml) and `config/samples/`, copied by [prepare.mjs](prepare.mjs) |
| Homepage | [index.md](src/content/docs/index.md) and [Hero.astro](src/components/Hero.astro) |
| 404 page | [404.md](src/content/docs/404.md) |
| Logos | [Full portal](../docs/assets/logo.png) for the README and chart, [compact render](../docs/assets/portal-icon.png) for the site header and favicon |

The homepage's address switcher reads the two YAML documents in the [routing guide](../docs/routing.md#add-one-route-per-world). Keep both routes in one `kubectl` heredoc with a `---` separator.

To add a guide, register its source, slug, navigation label and description in [guides.mjs](guides.mjs), which also resolves links for the site. Then add the slug to a section in [navigation.mjs](navigation.mjs). The order there sets the sidebar and previous/next links, and the first page is the section's tab destination.

## Publish

The `Docs` check in [Pull Request](../.github/workflows/pull-request.yml) verifies the generated HTML and links. On `main`, [Dev Release](../.github/workflows/dev-release.yml) deploys `site/dist/` to [gateway.qumine.io](https://gateway.qumine.io/) through GitHub Pages, independently of Gateway releases.

## Artwork

The logos and the daylight and dusk worlds are rendered in Blender Cycles. Block materials use [Vanilla Normals Renewed by Poudingue](https://github.com/Poudingue/Vanilla-Normals-Renewed) and the [CC0 16×16 Block Texture Set by ARoachIFoundOnMyPillow](https://opengameart.org/content/16x16-block-texture-set). The site ships only the rendered scenes.
