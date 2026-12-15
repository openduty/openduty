# Seen before: similar incidents and search

When something pages, the useful question is "have we seen this, and what fixed it?". Open an incident and the **Seen
before** card lists past resolved incidents that share its words, with what resolved them, an excerpt of the review
and the service's runbook. It uses Postgres full-text search and nothing else: no model, no extension, nothing leaves
your database.

## Browse and share incidents

On **Incidents**, combine a state tab, service and urgency with a search such as `"disk full" or timeout -staging`.
Search covers the last 730 days and ranks matches by relevance. Clear the search to browse all dates, newest first.
Use **Next** and **Previous** to page through results. Copy the URL to share the filters and page. The list refreshes
every five seconds, so new incidents can shift page boundaries. Bulk selections stay on the current page only.

Both `GET /api/v1/incidents` and `GET /api/v1/incidents/search` accept `state`, `service_id` (UUID), `urgency`
(`high` or `low`) and a zero-based `offset` alongside `limit`. For example, `/api/v1/incidents?urgency=high&limit=100&offset=100`
returns the second page of high-urgency incidents.

## What is searched

The title, merged alert summaries, notes (including those written by agents), the resolution note and the
post-incident review. Titles weigh most, then resolution and review, then notes, then alert text. Words are stemmed
("pruning" finds "pruned") and common words ignored, in English.

## What counts as similar

A past incident that was **resolved**, began **before** this one, within the last 180 days (up to 730), and shares at
least **two distinct words** with it (or the one word, for a one-word title). Ranking is by how densely the words
appear, with an incident on the **same service** counted 1.5 times. The words each match shares are shown, so the
reason is visible. This is word overlap, not meaning: an incident worded entirely differently is not found, and
common words in your own vocabulary can match things that are unrelated.

## API

- `GET /api/v1/incidents/{id}/similar?limit=5&days=180` (limit 1 to 20, days 1 to 730)
- `GET /api/v1/incidents/search?q=...` takes web-search syntax: all words required, `or` between them, `"quoted
  phrases"`, and a leading `-` to exclude a word. It also finds open incidents.
- The incident context pack (`GET /api/v1/incidents/{id}/context`) includes `similar_by_words`.
- MCP: the `similar_incidents` and `search_incidents` read tools.

Both need only read access. Results from outside the organization are never returned (row-level security), and every
text field in them is marked as untrusted data in `untrusted_fields`.

## Secrets

Text goes through the same redaction used for evidence and status pages before it is indexed (URL credentials,
bearer tokens, cloud and API keys, `password=` style pairs, and similar), and only lexemes are stored, never the text.
A password pasted into a note is not searchable, and the text shown beside a match is redacted again. Redaction is
pattern based and errs towards removing too much; it cannot recognize a secret that has no recognizable shape.

## How it stays current

A change to a title, resolution note, state, note or review marks the incident; the next search for the organization
re-indexes what is marked, up to 2000 incidents per request, so results are not stale and there is no background job.
The first search after upgrading indexes the existing history (a test with 20,000 incidents indexed in about 2.5
seconds and searched in about 160 ms; the index for that history was under 10 MiB).

## Not included: vectors

Semantic matching with embeddings (pgvector and a model) is the issue's second phase, and is not built. It needs a
model endpoint and an extension many hosts lack, and should only be added if this proves not to be enough.
