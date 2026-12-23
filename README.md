# zotero-local

`zotero-local` is a standalone Go CLI for reading a local Zotero 7 library and
performing approval-bound single-PDF imports via Zotero's local API and
Connector endpoints.

## Prerequisites

- **Zotero 7 desktop** running locally.
- **Local API enabled**: **Settings -> Advanced -> Allow other applications on
  this computer to communicate with Zotero**.
- Optional endpoint override: `ZOTERO_LOCAL_URL` (defaults to
  `http://127.0.0.1:23119`; localhost requests bypass environment HTTP proxies
  and do not require `ZOTERO_API_KEY`).

## Installation

### Nix profile

```sh
nix profile install github:zydtiger/zotero-local
```

### Nix flake input

```nix
{
  inputs.zotero-local.url = "github:zydtiger/zotero-local";
}
```

Use `inputs.zotero-local.packages.${system}.default` (supports
`aarch64-darwin`, `x86_64-darwin`, `aarch64-linux`, and `x86_64-linux`).

### Build from source

Requires Go `1.27+`:

```sh
go build -o bin/zotero-local ./cmd/zotero-local
```

## Usage

All commands emit structured JSON to stdout.

### Read commands

```sh
# Paginated search with attachment-to-parent resolution and optional indexed PDF text
zotero-local research (-q|--query) QUERY [--limit N] [--offset N] [--fulltext]

# Inspect one item, its children, and optional indexed PDF text
zotero-local inspect [--fulltext] KEY

# Exact normalized DOI and/or title duplicate check with PDF presence
zotero-local duplicate [--title TITLE] [--doi DOI]

# Inspect the active editable private-library Connector target
zotero-local target

# Direct local API reads
zotero-local item KEY
zotero-local children KEY
zotero-local fulltext ATTACHMENT_KEY
zotero-local subset KEY [KEY ...]
zotero-local collections | tags | doiindex | itemtypes
```

### Approval-bound import (`prepare` -> `import`)

The only write operation creates one new bibliographic item and attaches one
existing verified local `.pdf` to the currently selected editable private
library or collection:

```sh
# 1. Inspect the active Zotero selection
zotero-local target

# 2. Validate fields, check duplicates, and write approval-bound metadata (never overwrites)
zotero-local prepare --check-duplicate \
  --metadata base-metadata.json \
  --pdf /path/to/paper.pdf \
  --output approved-metadata.json

# 3. After explicit user approval, verify hashes/target/duplicates and import with read-back checks
zotero-local import \
  --metadata approved-metadata.json \
  --pdf /path/to/paper.pdf
```

### Exit codes

- `0`: success (JSON on stdout, or help text on stderr).
- `2`: usage, validation, precondition, or pre-write transport error (`{"status": "error", "error": ...}` on stderr).
- `3`: post-write or in-flight write failure (`status: "partial"` or `status: "uncertain"` on stderr with `import_id`, `target`, `item_key`, `stage`, and `error`). Do not retry or delete blindly; inspect the reported item in Zotero first.

## Agent skill

This repository ships a self-contained agent usage guide in [SKILL.md](SKILL.md).

## License

[MIT](LICENSE)
