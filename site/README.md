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

The site lives at <https://envs.spwn.gg>, served by the Cloudflare Worker `spwn-env-site` as static assets.
`wrangler.jsonc` in this directory is the whole configuration: it uploads this directory (minus the files in
`.assetsignore`) and binds the custom domain `envs.spwn.gg` (and the old `env.spwn.gg`, kept so existing links work), which also creates the DNS record in the `spwn.gg`
zone on the first deploy. Nothing is installed on the host; `npx` fetches wrangler on demand.

Deploy by hand from the repo root (prints the account it will use first with `npx wrangler whoami`):

```sh
npx wrangler deploy --config site/wrangler.jsonc
```

Pushes to `main` that touch `site/` deploy automatically through `.github/workflows/site.yml`, which needs
the repository secrets `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID`.

`.nojekyll` stays so the directory still works on GitHub Pages if that is ever needed. Every link is relative,
so the site works at a sub-path too.

## Editing

The pages are hand-written. The docs share one header, sidebar and footer; when you change those, change them
in every file under `docs/`. Content follows `product_requirements/` and `design/001-architecture.md`: when
the spec or a PRD changes, update the matching page (`docs/spwn-yaml.html` mirrors
`product_requirements/spec/spwn-yaml-v1.md`, `docs/status.html` mirrors the feature index and the
non-functional targets). Keys and verbs the current build does not run yet are marked as such on the page;
unmark them when they ship.
