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
("pruning" finds "pruned") and common words ignored, in English. After redaction, the index includes up to
500 characters from each of the 20 most recent distinct alert summaries, 2,000 from each of the latest 50 notes
and 20,000 from the review. Similarity uses up to 20 distinct terms from the current title and alert summaries.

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

A new alert summary, note or review, or a change to the title, resolution, state or review text, queues the
incident for indexing. Each search processes up to 2,000 queued incidents in that organization. Migration 0088
clears the old search vectors and queues them for rebuilding. Results can be incomplete or stale until enough
searches have run to clear the queue. There is no background job.

## Measure a large history

Use a fresh disposable database prepared as in [Contributing](../CONTRIBUTING.md) and export the three
`OPENDUTY_TEST_{OWNER,APP,CLAIM}_URL` variables for it. Without them the test skips.

```sh
go test ./internal/api -count=1 -v -run '^TestAHistoryOfTensOfThousandsIsIndexedAndSearchedQuickly$'
```

On local PostgreSQL 17.12 (arm64), 20,000 synthetic resolved incidents with short titles and resolution notes
plus one open incident took 2.19 seconds to index across repeated similarity requests, including the searches.
Vectors occupied 2,773,626 bytes. The search table including indexes grew by 9,650,176 bytes, excluding the dirty
queue. Five subsequent requests returned five matches each in 128–131 ms. Relation growth measures the entire
table, so concurrent writes or reused pages affect it. Long reviews and concurrent traffic were not measured.

## Not included: vectors

Semantic matching with embeddings (pgvector and a model) is the issue's second phase, and is not built. It needs a
model endpoint and an extension many hosts lack, and should only be added if this proves not to be enough.
