# Status page subscribers

Customers can subscribe to a status page by email or text message and are told when you post an update or move one to
the next stage (investigating, identified, monitoring, resolved).

## Turn it on

1. Set `OPENDUTY_SIGNING_SECRET` on the core **and** the notify service (the Helm chart and the compose file already
   share it). Confirmation and unsubscribe links are signed with it. Without it the form is not shown and the API says
   subscriptions are switched off. **Changing the secret invalidates every link already sent**, so people who were
   waiting to confirm have to ask again. Unsubscribe links in earlier updates stop working too.
2. On the status page's card in the web app, tick *Let customers subscribe by email* and/or *by text message*. Both are
   off by default, per page. The public page then shows a "Get updates" form.
3. Email needs a working SMTP setup and text messages need an SMS provider (see
   [notifications](notifications.md)). Each text costs money: every confirmation and every update is one message to each
   subscriber.
4. Behind a reverse proxy, set `OPENDUTY_TRUST_PROXY_HEADERS=true` on the core. Rate limits are counted per client, and
   without this every visitor looks like the proxy. Only set it when a proxy you control sets `X-Forwarded-For`: the
   last entry of that header is used, so it must be the one your proxy added.

## What subscribers experience

- They enter an address. **Nothing is subscribed until they confirm**: they get one message with a link, open it, and
  press a button. Opening the link does not confirm by itself, so mail scanners that fetch links cannot subscribe
  anyone.
- The answer to "subscribe" is the same whether the address is new or already subscribed, so the form cannot be used to
  find out who is subscribed.
- Every update carries an unsubscribe link (and, for email, `List-Unsubscribe` headers so mail apps offer one click).
  The same rule applies: opening the link shows a button, pressing it unsubscribes. Unsubscribing works even if the page
  has since been unpublished.
- A request that is not confirmed within 48 hours expires and is deleted.
- On a custom domain the form and the links use that domain once its certificate state is *issued*. Otherwise they use
  the server's base address (single-organization installs only; multi-tenant installs need a custom domain for links to
  work, and the delivery fails with a clear error until then).

## What you see and can do

The page card shows how many are confirmed and how many are waiting, and *View subscribers* lists them with a button to
remove one. Removing someone does not stop them subscribing again. Only people who can manage the organization see
addresses. Subscribers are never shown on the public page or in its JSON.

Updates go out when you post one and when you change its stage. Editing the words of an update, or setting the stage it
already has, sends nothing. Nothing is sent for a draft page. Updates carry only the text you wrote for the page,
already passed through the usual credential scrubbing, never incident details.

## Abuse limits

These are built in and not configurable:

| Limit | Value |
| --- | --- |
| Requests from one client | 10 per hour, counted whatever the outcome (IPv6 clients by /64) |
| Confirmation messages to one address on one page | 3 per day |
| Confirmation messages from one page | 300 per day by email, 30 per day by text |
| Subscribers on one page | 5000 |

Over a limit the visitor gets HTTP 429 with `Retry-After`. The form also has a hidden field that real visitors never
fill in; a request that fills it gets the normal success page and nothing is stored or sent.

What is stored for rate limiting is a keyed hash of the client and of the address, not the values themselves, and it is
deleted after two days. Subscriber addresses are stored in the clear, because they have to be written to, until the
subscriber unsubscribes or you remove them.

## Not included

- Replying STOP to a text does not unsubscribe (the provider's own STOP handling applies to its numbers). The message
  carries an unsubscribe link.
- No per-component subscriptions: a subscriber hears about every update on the page.
- No webhook, RSS or Slack subscribers.
- Updates are not re-sent when a delivery fails after its retries.

Subscriptions are for public pages. A [members-only page](private-status-pages.md) has no subscribers.
