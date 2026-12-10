# Runbook links and post-incident reviews

## Runbook link

Give a service a link to its runbook (a wiki page, a repository, a doc) and responders get it on
every incident for that service: a **Runbook** link beside the incident title, and the same
`runbook_url` field in the incident API.

Set it when creating a service, or later from **Services → Edit**, or over the API:

```
PATCH /api/v1/services/{id}   {"runbook_url": "https://wiki.example.com/runbooks/checkout"}
```

An empty string clears it; leaving the field out keeps it. Rules: an `http` or `https` link, no
spaces, at most 2048 characters, and **no username or password in the link** (everyone who can see
the service would see them). `javascript:`, `data:` and similar links are refused, and links open in
a new tab without passing your console's address along.

The link is read when the incident is shown, so changing it updates incidents that are already open.
It is not sent in notifications and is never shown on public status pages.

## Post-incident review

Every incident page has a **Post-incident review** section. **Start review** opens a Markdown
editor filled with a draft built from the incident:

- a table with the service, severity, urgency, source, when it started, and how long to acknowledge and to resolve,
- the timeline in UTC, with people shown by name,
- empty sections to fill in: Summary, Impact, Root cause, What went well, What went wrong, Action items.

Duplicate alerts merged into the incident are folded into one line. Only the human-readable parts
of an event (its summary, note or reason) are copied in: recipients' phone numbers and email
addresses and raw alert payloads are never put into the draft.

Nothing is saved until you press **Save review**. Mark it **Final** once the incident is resolved
(an open incident can only have a draft). Anyone who can respond to incidents can write one; anyone
who can see the incident can read it. One review per incident; saving again replaces the text.

The draft is a **snapshot** of the timeline when you opened the editor. If the incident has moved
on (say you started the review while it was open and then resolved it), use **Replace with a fresh
draft**, which discards the text in the editor, and re-apply your notes. A saved review is never
changed behind your back.

```
GET /api/v1/incidents/{id}/review   -> {"review": {...saved or draft...}, "draft": "...fresh draft..."}
PUT /api/v1/incidents/{id}/review   {"body": "...", "status": "draft" | "final"}   (50,000 characters at most)
```

The review is stored as Markdown text and shown as plain text; it is not rendered as HTML.
