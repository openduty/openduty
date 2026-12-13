# Private status pages

A status page can be public (the default) or **members only**: readable by signed-in members of your organization and
nobody else. Use it to tell staff about an outage or a maintenance window without publishing your service inventory.

## Choose who can read a page

1. Open **Status pages** and pick *Members only* in the page's selector, or choose it when you create the page. You
   need the administrator role.
2. Confirm. The prompt says how many people can read it, and, if the page has subscribers, that they are removed.
3. Members open the page from the **Status pages** list (*Open the members view*). It looks like the public page:
   component status, 90-day history, planned maintenance and the updates you write.

Existing pages stay public. Switching back to *Public* works the same way and needs the same confirmation.

## What changes

| | Public | Members only |
| --- | --- | --- |
| `/status/<slug>`, the JSON feed and custom domains | anyone | a signed-in member of the organization |
| Everyone else | | the same `404` as a page that does not exist (on a custom domain, `401`) |
| Subscribers (email, text message) | optional | none; the forms are gone |
| Caching | shared caches allowed | `Cache-Control: private, no-store` and `Vary: Authorization` |

A visitor who is not a member learns nothing: not the title, not the components, not whether the slug exists.

- **Switching a public page to members only** removes its subscribers, because they are people outside the
  organization. If there are any, the API refuses until you send `confirm_remove_subscribers: true`. Their queued
  messages go with them, and the delivery worker would cancel any that were left.
- **Removing a person from the organization, or signing a session out,** ends their access immediately. Nothing is
  copied anywhere that outlives it.
- Every member can read a published members-only page whatever their role. A draft is visible to administrators only.
- The text you write in updates is visible to every member. It is still redacted for credentials, but do not rely on that.

## From scripts

```sh
# Read the JSON feed of a members-only page with a session token.
curl -H "Authorization: Bearer $OPENDUTY_TOKEN" https://od.example/status/staff/json

# The same page by id, wherever the server runs (this is what the web app uses).
curl -H "Authorization: Bearer $OPENDUTY_TOKEN" https://od.example/api/v1/status-pages/$ID/view

# Make a page members only (administrators).
curl -X PATCH -H "Authorization: Bearer $OPENDUTY_TOKEN" -d '{"audience":"members"}' \
  https://od.example/api/v1/status-pages/$ID
```

A browser cannot send the session token when you open a plain link, so people read a members-only page inside the web
app. The `/status/<slug>` and custom-domain addresses are for API clients that send the header. Service and ingest
tokens do not open these pages: it takes a person's session.

## Limits

- On a custom domain the host is visible, so a members-only page there answers `401` rather than `404`.
- Browsers cannot sign in on a custom domain, since the session lives on your OpenDuty address. Read the page in the
  web app instead.
