# Status page subscribers

Public pages offer RSS and can send updates by email, SMS, HTTPS webhook or Slack.
Customers can follow the whole page or select components. The same selection applies
when a post moves to another stage.

## Read the RSS feed

Choose **RSS feed for all updates** or the RSS link beside a component. Readers can
also discover the feed from the page's HTML. The feed lives at `/status/<slug>/rss`
or `/rss` on a custom domain. It includes the same recent public posts as the page
(up to 50 from the last 14 days). No account, confirmation or signing secret is
needed. Members-only and unpublished pages have no public feed.

## Turn it on

1. Set `OPENDUTY_SIGNING_SECRET` on the core **and** the notify service (the Helm chart and the compose file already
   share it). Confirmation and unsubscribe links are signed with it. Without it the form is not shown and the API says
   subscriptions are switched off. **Changing the secret invalidates every link already sent**, so people who were
   waiting to confirm have to ask again. Unsubscribe links in earlier updates stop working too.
2. On the status page's card, enable the channels customers can choose. All four
   delivery methods are off by default. Turning off a method stops new signups.
   Remove existing subscribers individually to stop their updates.
3. Email needs a working SMTP setup and text messages need an SMS provider (see
   [notifications](notifications.md)). Each text costs money: every confirmation and every update is one message to each
   subscriber.
4. Behind a reverse proxy, set `OPENDUTY_TRUST_PROXY_HEADERS=true` on the core. Rate limits are counted per client, and
   without this every visitor looks like the proxy. Only set it when a proxy you control sets `X-Forwarded-For`: the
   last entry of that header is used, so it must be the one your proxy added.

## What subscribers experience

- They choose a channel, enter a destination and optionally select components. **Nothing is subscribed until they confirm**: they get one message with a link, open it, and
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

## Webhooks and Slack

For Slack, paste the incoming webhook URL for the channel. Someone in the channel
must open the confirmation link and press the button. Anyone with the unsubscribe
link can stop delivery to that channel.

For an HTTPS webhook, use a public receiver. It must accept JSON POST requests,
return a 2xx response and show the initial `confirm_url` to a human. Redirects are
not followed. The sender blocks private and loopback addresses. A typical update
looks like this.

```json
{
  "version": 1,
  "event": "status_update",
  "delivery_id": "05c04dc4-879c-42d2-8d16-90d17b5d71d1",
  "page_url": "https://status.example.com",
  "subject": "Acme: Search (Resolved)",
  "message": "Acme\nResolved: Search\n\nSearch is back.\n\nUnsubscribe: https://status.example.com/unsubscribe/...",
  "unsubscribe_url": "https://status.example.com/unsubscribe/..."
}
```

The first event is `status_confirm` and includes `confirm_url` instead of
`unsubscribe_url`. Deduplicate by `delivery_id`, also sent in `X-OpenDuty-Delivery`.
Public subscriber webhooks do not use the incident webhook signing secret.
Treat URLs and confirmation links as credentials. The server encrypts webhook
destinations with a key derived from the signing secret. After rotating that secret,
remove those subscriptions and ask their owners to subscribe again.

## What you see and can do

The page card shows how many are confirmed and how many are waiting, and *View subscribers* lists them with a button to
remove one. Removing someone does not stop them subscribing again. Only people who can manage the organization see
email addresses and phone numbers. Webhook and Slack destinations show a short identifier. Subscribers are never shown on the public page or in its JSON.

Updates go out when you post one and when you change its stage. Editing the words of an update, or setting the stage it
already has, sends nothing. Nothing is sent for a draft page. Updates carry only the text you wrote for the page,
already passed through the usual credential scrubbing, never incident details.

Select affected components when creating an update. A subscriber receives one
message if any chosen component matches. Leaving the update unscoped reaches
everyone. Leaving the subscription unscoped follows everything. Removing a
component does not expand old subscriptions. To change a selection, unsubscribe
and sign up again. API clients pass `components` as an array of the page's
component `key` values when creating a post.

The worker makes up to five attempts for transient delivery failures, with
exponential backoff. Webhook timeouts, HTTP 408, 429 and server errors are retried.
A manager can use **Retry failed deliveries** on a published post to requeue only
the failed deliveries of its current stage. This resends the original message
and preserves delivery IDs. Successful deliveries and confirmation requests are
excluded. A receiver may already have processed a timed-out request.

## Abuse limits

These are built in and not configurable:

| Limit | Value |
| --- | --- |
| Requests from one client | 10 per hour, counted whatever the outcome (IPv6 clients by /64) |
| Confirmation messages to one address on one page | 3 per day |
| Confirmation messages from one page | 300 per day per channel, except 30 by text |
| Subscribers on one page | 5000 |

Over a limit the visitor gets HTTP 429 with `Retry-After`. The form also has a hidden field that real visitors never
fill in; a request that fills it gets the normal success page and nothing is stored or sent.

What is stored for rate limiting is a keyed hash of the client and of the address, not the values themselves, and it is
deleted after two days. Email addresses and phone numbers are stored in the clear, because they have to be written to, until the
subscriber unsubscribes or you remove them.

## Not included

- Replying STOP to a text does not unsubscribe (the provider's own STOP handling applies to its numbers). The message
  carries an unsubscribe link.

Subscriptions are for public pages. A [members-only page](private-status-pages.md) has no subscribers.
