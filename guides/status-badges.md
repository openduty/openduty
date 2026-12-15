# Status badges and an embeddable widget

A public status page can show its state somewhere else: as a badge in a README or on a website, or as a small pill
dropped into any page with one line.

Open **Status pages**, find the page, and copy a snippet from *Badges and widget*. Nothing is served until the page is
published.

## Badges

SVG images, for `<img>` or Markdown. Replace `https://status.example.com/status/acme` with your page's address (on a
custom domain the address is the domain's root, for example `https://status.acme.example`).

| Address | Shows |
| --- | --- |
| `/status/acme/badge.svg` | the page's overall state: operational, degraded, major outage |
| `/status/acme/badge.svg?component=API` | one component's state, which also includes *maintenance* |
| `/status/acme/uptime.svg` | the share of the last 90 days with no incident, across every component |
| `/status/acme/uptime.svg?component=API` | the same for one component |

Options, for any badge:

- `label=…` replaces the left-hand text (up to 30 characters; control characters are dropped).
- `style=flat-square` gives square corners and no shine. The default is `flat`.
- `component=…` must match a component's name exactly. A name that does not exist is a `404`.

```markdown
[![Acme status](https://status.example.com/status/acme/badge.svg)](https://status.example.com/status/acme)
![API uptime](https://status.example.com/status/acme/uptime.svg?component=API&style=flat-square)
```

Colours: green is operational, amber degraded, red a major outage, blue maintenance, grey no data. The uptime badge is
green at 100%, amber from 95%, red below that, and it is **days**, not minutes: it is the same coarse figure the page
shows ("of days incident-free"), because the public page never exposes how long an incident lasted.

## The widget

One line adds a small pill, "Acme Status: operational", linking to the page:

```html
<script src="https://status.example.com/status/acme/widget.js" async></script>
```

The script is the same for every page and reads only its own address. It inserts a sandboxed `iframe` of
`/status/acme/embed`, so nothing from your status page is parsed or run inside the site that embeds it, and the card
has no script of its own. `data-width="320"` on the script tag changes the frame's width (default 260 pixels). If you
would rather not run a script at all, use the frame directly:

```html
<iframe src="https://status.example.com/status/acme/embed" title="Service status"
        style="border:0;width:260px;height:40px" sandbox="allow-popups allow-popups-to-escape-sandbox"></iframe>
```

## What they can and cannot show

- **Only what the public page already shows:** component names, their current state and the coarse per-day history.
  No incident titles, durations, notes or posts.
- **Public pages only.** A page that is unpublished, a members-only page, a slug that does not exist and a component
  that does not exist all answer the same `404`, so a badge tells a visitor nothing the page would not. A members-only
  page has no badge even for a signed-in member.
- On a custom domain the paths are the domain's root (`/badge.svg`, `/uptime.svg`, `/embed`, `/widget.js`). In
  multi-tenant mode the `/status/<slug>/…` form does not exist, as for the page.
- Every value drawn into an image or card is escaped, including `label` and component names. The images are served with
  a `Content-Security-Policy` that forbids script and with `sandbox`, so they are inert even when opened directly.
- Cacheable like the page: `Cache-Control: public, max-age=30` and an `ETag`. GitHub and other image proxies may keep a
  badge for longer than that.

## What has and has not been tried

- The routes, escaping, colours, the 404 rules, the custom-domain paths and the headers are covered by tests against a
  real database. The SVG is checked to be well-formed XML with no script or event attributes.
- Not checked in every renderer. The badge text width is estimated (it is drawn in 11 pixel Verdana), so in a viewer that
  substitutes a very different font a long label can sit tight in its box.
- A browser test (Chromium, Firefox and WebKit) copies the snippets from the Status pages screen, loads the widget script
  into a page and sees the frame show "Embed Status: operational", and loads a badge as an image. That page was served
  from the same address as the status page, **not from a different site**: nothing here has been tried on a third-party
  site, in a README on a real hosting site, or through an image proxy.
