---
name: zotero-local
description: Query a local Zotero 7 library and perform approval-bound single-PDF imports via Zotero's local API and Connector endpoints.
---

# Local Zotero 7 CLI

Use `zotero-local` to read a local Zotero 7 library and, only with explicit
approval, create one new bibliographic item with one existing verified local
`.pdf` attachment. All commands emit JSON to stdout and talk directly to the
local Zotero API and Connector endpoints without Pyzotero, direct database
edits, or the Zotero Web API.

## Prerequisites and environment

- Zotero 7 desktop is running locally.
- Local API access is enabled in Zotero: **Settings -> Advanced -> Allow other
  applications on this computer to communicate with Zotero**.
- `zotero-local` is on `PATH`.
- `ZOTERO_LOCAL_URL` defaults to `http://127.0.0.1:23119`; set it only to
  override the local endpoint. Localhost requests bypass environment HTTP proxy
  variables automatically, and `ZOTERO_API_KEY` is never required.

## Read commands

Read commands require no write approval and emit JSON to stdout.

### Search and inspect

- `zotero-local research (-q|--query) QUERY [--limit N] [--offset N] [--fulltext]`
  - Searches one bounded page (`--limit` `1..100`, default `20`; `--offset`
    nonnegative, default `0`) and resolves matching attachments to unique parent
    bibliographic records with children expanded (`annotation` and `highlight`
    children omitted).
  - Returns `status`, `query`, `next_offset` (`null` when no further page),
    `matched_records`, and `items`. Continue with `--offset NEXT_OFFSET` when
    `next_offset` is non-null; parent records may recur across pages.
  - `--fulltext` includes indexed PDF text per attachment (`indexed`, `empty`,
    or `not_indexed`) without downloading files. Other API errors fail the
    command.
- `zotero-local inspect [--fulltext] KEY`
  - Reads one item (resolving a child key to its parent), its non-annotation
    children, and optional `pdf_texts`. Returns `status: "ok"`, `item`,
    `children`, and `pdf_texts`.
- `zotero-local duplicate [--title TITLE] [--doi DOI]`
  - Requires at least one of `--title` or `--doi`.
  - Checks normalized DOI (including DOIs embedded in `extra`) and exact
    NFKD-normalized title across bibliographic items.
  - Returns `{"status": "duplicate"|"not_found", "match": {"key", "title", "has_pdf"} | null}`.
- `zotero-local target`
  - Queries the active Connector selection and verifies it is an editable
    destination in the local private user library.
  - Returns `{"status": "ready", "target": {"id": "...", "name": "..."}}`.

### Direct local API reads

Each returns `{"status": "ok", "result": ...}` (list reads automatically follow
`Link: rel="next"` pagination):

- `zotero-local item KEY` — raw item JSON.
- `zotero-local children KEY` — all child items of `KEY`.
- `zotero-local fulltext ATTACHMENT_KEY` — indexed fulltext payload for one
  attachment.
- `zotero-local subset KEY [KEY ...]` — deduplicated item lookup in 50-key
  batches.
- `zotero-local collections` — all collections.
- `zotero-local tags` — all tags.
- `zotero-local doiindex` — maps each normalized DOI found in top-level
  bibliographic `DOI` fields and `extra` text to a list of matching item keys
  (retaining duplicates).
- `zotero-local itemtypes` — Zotero item types schema.

## Approval-bound write protocol (`prepare` -> `import`)

The only supported write is creating one new bibliographic item and attaching
one existing, verified local `.pdf` file. Never download papers, create
collections, update, delete, move, tag, merge, or attach files to existing
items.

### 1. Confirm the active Zotero target

Inspect the currently selected editable private-library target:

```sh
zotero-local target
```

`zotero-local` never changes Zotero's selection. `prepare` reads the current
Connector selection itself and binds that exact target ID and name.

### 2. Prepare approval-bound metadata

Run `prepare` with a base metadata JSON file (or `-` for stdin), an existing
local `.pdf` path, and a fresh output path (`prepare` uses `O_EXCL` and refuses
to overwrite existing files):

```sh
zotero-local prepare --check-duplicate \
  --metadata base-metadata.json \
  --pdf /path/to/paper.pdf \
  --output approved-metadata.json
```

Validation and binding rules enforced by `prepare`:

- **Allowlisted read-back-verifiable fields only**: `itemType` (defaults to
  `preprint`; cannot be `attachment`, `note`, or `annotation`), `title`
  (required, non-empty), `creators` (non-empty list of non-empty objects),
  `abstractNote`, `date`, `DOI`, `url`, `repository`, `archiveID`, `extra`,
  `publicationTitle`, `volume`, `issue`, `pages`, `publisher`, `place`,
  `language`, `shortTitle`, `series`, `seriesTitle`, `ISBN`, `ISSN`, `version`,
  `rights`, `libraryCatalog`, and `accessDate`. Every present field other than
  `creators` must be a non-empty string. Unknown fields and pre-existing
  `Zotero Skill ...` marker lines in `extra` are rejected.
- **`--check-duplicate`**: checks normalized DOI and title first; if a match
  exists, returns `{"status": "duplicate", "match": ...}` without writing the
  output file.
- **Integrity binding**: embeds a unique UUID `import_id`, `pdf_sha256`,
  `metadata_sha256`, bound `target` (`id` and `name`), and `approval_sha256` as
  marker lines in `extra`, and returns all values in JSON (`status: "prepared"`).

### 3. Obtain explicit user approval

Present the exact prepared metadata (including all target and integrity
markers), title, DOI, verified PDF path, and bound target name and ID. Obtain
explicit user approval immediately before running `import`. A general request
to search, download, or add useful papers is not approval.

### 4. Execute `import`

```sh
zotero-local import \
  --metadata approved-metadata.json \
  --pdf /path/to/paper.pdf
```

Before writing, `import` freezes the PDF into an unlinked temporary copy and
rejects any mismatch in `metadata_sha256`, `approval_sha256`, `pdf_sha256`,
existing `import_id`, or active Connector target. If a duplicate already exists,
it returns `{"status": "duplicate", "item_key": ..., "has_pdf": ...}` without
writing. On write, it creates the item via `/connector/saveItems`, uploads the
frozen `application/pdf` via `/connector/saveAttachment`, and verifies read-back
of every approved field, the `import_id`, and exactly one matching PDF
attachment (read-back confirms attachment metadata binding, not a hash of
Zotero's stored attachment bytes). On success it returns `status: "imported"`
with `item_key`, `import_id`, `pdf_sha256`, and `target`.

## Exit codes and failure recovery

- `0`: success (JSON on stdout; help output prints to stderr).
- `2`: usage, validation, precondition, or pre-write transport error
  (`{"status": "error", "error": "..."}` on stderr, or usage text when no
  subcommand is supplied).
- `3`: post-write or in-flight write failure on stderr containing `status`,
  `metadata_state`, `metadata_created`, `attachment_attempted`,
  `attachment_verified`, `stage`, `error`, `import_id`, `target`, `item_key`,
  and `recovery`:
  - `status: "partial"`: metadata creation succeeded, but attachment upload or
    read-back verification failed.
  - `status: "uncertain"`: Connector transport failed around metadata creation
    and creation state is unknown.

Never retry or delete a failed write blindly. Preserve `import_id`, `target`,
`item_key`, `stage`, and `error`, and inspect that exact item in Zotero before
any separately approved recovery.
