# spwn website

The landing page and the docs site, as static HTML and CSS with no build step: `index.html` is the landing
page, `docs/` the documentation, `assets/` the shared stylesheet, script and favicon. Nothing here needs a
toolchain on the host (design §0); the fonts load from Google Fonts and fall back to system faces offline.

## Preview

Any static file server works. The `.claude/launch.json` entry `site` serves this directory on port 8787:

```sh
python3 -m http.server 8787 -d site
```

## Deploy

Point GitHub Pages (or Cloudflare Pages, Netlify) at the `site/` directory. `.nojekyll` keeps GitHub from
running Jekyll. Every link is relative, so the site works at a sub-path too.

## Editing

The pages are hand-written. The docs share one header, sidebar and footer; when you change those, change them
in every file under `docs/`. Content follows `product_requirements/` and `design/001-architecture.md`: when
the spec or a PRD changes, update the matching page (`docs/spwn-toml.html` mirrors
`product_requirements/spec/spwn-toml-v1.md`, `docs/status.html` mirrors the feature index and the
non-functional targets). Keys and verbs the current build does not run yet are marked as such on the page;
unmark them when they ship.
