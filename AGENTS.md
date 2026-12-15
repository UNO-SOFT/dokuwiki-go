# AGENTS.md

## Project overview

Go CLI and library for reading a DokuWiki instance through its JSON-RPC API, recursively dumping pages and media to static HTML, and optionally rendering a PDF with an embedded `htmldoc`.

- Go module: `github.com/UNO-SOFT/dokuwiki-go`, requires Go 1.27 (`go 1.27.0`).
- Source license headers: AGPL-3.0 (`SPDX-License-Identifier: AGPL-3.0`).
- Main packages:
  - `main.go` — CLI (built on `github.com/UNO-SOFT/cli`).
  - `rest/` — generated DokuWiki API client (`dokuwiki_rest.gen.go`) plus hand-written helpers in `rest/gen.go`.
  - `dump/` — recursive page/media dumper, hierarchical-to-flat `Convert` helper (`dump/convert.go`), and HTML index generator.
- `htmldoc-data.zip` is committed and embedded into the binary via `//go:embed`; it contains the static `htmldoc` binary plus fonts/data.

## Commands

```sh
go build .                  # build the CLI
go run . --help             # CLI help
go test -vet=off ./...      # run existing unit tests
go vet ./...                # currently reports pre-existing issues (see below)
go generate ./rest          # regenerate rest/dokuwiki_rest.gen.go from rest/dokuwiki.json
```

- `go test ./...` currently fails because `go test` runs `go vet` and there are pre-existing vet errors:
  - `rest/gen.go:57:2: unreachable code` (trailing `return nil` after if/else that always returns)
  - `dump/dump.go:553:7: call to slog.Logger.Error missing a final value`
- `TestHRef/flat` in `dump/dump_test.go` currently fails: it still expects the flat root page to map to `./00.html`, while the implementation now returns `./.html` and `dump.WriteIndex` drops the root element with `./.html`.
- No Makefile, CI config, or linter config is present.

## CLI behavior and configuration

Root command is `dokuwiki`, with subcommands: `history`, `html`, `links`, `info`, `recent`, `dump`, `convert`, `htmldoc`.

Root flags:
- `-base` (default `https://wiki.unosoft.hu`) — DokuWiki base URL.
- `-rpc` — JSON-RPC endpoint, default `<base>/lib/exe/jsonrpc.php`.
- `-wiki` — wiki page URL, default `<base>/doku.php`.
- `-api-key-env-name` (default `DOKUWIKI_API_KEY`) — env var holding the bearer token.
- `-verbose` / `-v`.

Gotcha: `-rpc` and `-wiki` defaults are computed once at flag registration from the default `-base` value; changing `-base` does not recompute them. Pass `-rpc` and `-wiki` explicitly when using another server.

Authentication is sent both as `Authorization: Bearer <token>` and `X-DokuWiki-Token: <token>` (see `dump.NewClient`). The API may require the DokuWiki `@remoteapi` group permission. Requests accept `application/json`; debug logging dumps full HTTP requests via `httputil.DumpRequestOut` when verbose/debug is enabled.

Page subcommands take wiki page IDs as positional args (`namespace:page`):
- `history [-first N] PAGE...`
- `html PAGE...`
- `links PAGE...`
- `info PAGE...`
- `recent [RFC3339 timestamp]` — recent page and media changes.
- `dump [flags] PAGE...`
- `convert [flags] INDIR [PAGE]` — convert an existing hierarchical or already-flat dump directory into the `dump -flat -separate-images` layout for `htmldoc`; `-o`/`-output` sets the destination directory (required); with `-htmldoc` (also implied by a `.pdf` output suffix) the conversion is written to a temporary directory which is then passed to `htmldoc`, and the output value is used as the PDF destination. A flat source is recognized by its top-level `.html` root page and all HTML files sitting directly in `INDIR`; its page names and links are kept as-is. For a hierarchical source the root page ID is optional: pass it with `-root PAGE` or as the second positional argument; when omitted it is deduced as the longest common prefix (on `:`-separated components) of the page IDs found in the dump. Pass it explicitly when the dump covers only part of a subtree, since the deduced root would then sit deeper than the real one and shift all flat names. Extracts embedded `data:` images into content-hashed files, rewrites `a[data-wiki-id]` links to flat names, copies existing relative image files, and regenerates `index.html`.
- `htmldoc [flags] FILE...` — directly invokes `htmldoc` with the embedded data dir when needed. Directory arguments are expanded to their HTML pages, non-HTML files are skipped, and pages are passed in dump/index order (root `.html` first, then the link order of `index.html`) so htmldoc produces a correctly ordered TOC.

`dump` flags:
- `-output`/`-o` destination directory (or `.pdf` path; a `.pdf` suffix auto-enables `-htmldoc`).
- `-force`/`-f` re-download even if a page file is newer than the page revision.
- `-separate-images` write images next to pages instead of embedding as data URLs.
- `-max-width` max image width in pixels (auto-set to 1024 for htmldoc/PDF).
- `-htmldoc` generate PDF via `htmldoc`.
- `-encoding` output charset (default `utf-8`).
- `-keep-tmp`/`-x` keep temporary dirs used for htmldoc.
- `-flat` flatten page hierarchy into a single directory.
- `-concurrency` default `-1` (uses `GOMAXPROCS`).

## Architecture and data flow

### `rest/`
- `dokuwiki.json` is the OpenAPI spec (DokuWiki JSON-RPC API, server URL `.../lib/exe/jsonrpc.php`).
- `dokuwiki_rest.gen.go` is generated by `oapi-codegen/v2` using `rest/cfg.yaml` (client + models, `prefer-skip-optional-pointer`). Do not edit the generated file manually.
- `rest/gen.go` contains hand-written helpers:
  - `CheckResponse` uses reflection on generated response types: returns nil when `GetJSON200()` is non-nil, returns `ErrNotFound` when the body contains `does not exist`, otherwise includes the HTTP status and body in the error.
  - `(*Client).Do` applies request editors and delegates to `http.Client.Do`; `ClientWithResponses.Do` forwards to the underlying doer, enabling arbitrary media downloads through the same auth client (`HttpRequestDoer` interface).
- The commented `go:generate` lines in `rest/gen.go` document how `dokuwiki.json` was fetched/normalized (download from `https://dokuwiki.org/lib/exe/openapi.php?spec=1`, replace `"type": "null"` with `"object"`), but only the `oapi-codegen` line is active.

### `dump/`
- Builder-style visitors/dumpers: `NewClient`, `NewVisitor`, `NewDumper`, `NewWithClient`, plus chainable setters (`DestDir`, `Force`, `EmbedImages`, `Encoding`, `MaxWidth`, `Flat`, `Concurrency`, `Client`).
- `visitor.GetInfo` fetches metadata; `Element.GetHTML` fetches rendered page HTML; `Element.ParseHTML`:
  - parses HTML with `goquery`;
  - rewrites `a[data-wiki-id]` links to relative paths and collects child page IDs;
  - downloads `img.media` through the API client, either as `data:` URLs (`imagesDir == ""`, embedded mode) or SHA-256-named files (base64 URL-safe hash + extension, local `./...` src) in separate-images mode;
  - applies `width`/`height` query params to inline styles and caps image width for HTMLDOC.
- `dumper.Walk` is a BFS queue over page IDs with an `errgroup` limit (default `GOMAXPROCS`). It deduplicates with `seen`, tolerates `ErrNotFound`, supports `ErrSkip` from the walk callback, and queues discovered children. Page files are considered fresh if their mtime is after the page revision (disabled by `force`).
- `dumper.Dump` skips IDs containing `:archiv`, transforms HTML by ensuring `<!DOCTYPE html>` and a UTF-8 `Content-Type` meta tag (or transcodes if `encoding` is non-UTF-8), writes files atomically with `renameio`, and collects exported `Element`s.
- Path naming (`HRef`, `RelHRef`, `id2ref`, `mkod`):
  - hierarchical mode maps `a:b:c` to `./a/b/c.html`; links between pages become relative paths;
  - flat mode strips the root prefix and joins namespace components with `.`, shortening a leading two-digit numeric component to those two digits (e.g. `01_x:02_y` -> `./01.02.html`); the root page maps to `./.html`;
  - components are escaped with `template.URLQueryEscaper`.
- `WriteIndex` renders a sorted HTML index (default template lists `Element.Title` links). It validates the template by detecting `ZgotmplZ`, sorts elements by ID, and removes the root element whose href is `./.html`.

### htmldoc integration
- `contrib/compile-htmldoc` documents/builds the static `htmldoc` binary (htmldoc 1.9.24, Alpine/musl via podman) and packages `fonts`, `data`, and `htmldoc` into `htmldoc-data.zip`.
- At runtime `mkHtmldocDataDir` first looks for `htmldoc` on `PATH` and `/usr/local/share/htmldoc/fonts`; if unavailable it extracts the embedded zip to a temp dir and uses the bundled binary and data dir.

## Conventions and gotchas

- JSON I/O uses `github.com/go-json-experiment/json`, not `encoding/json`.
- Atomic file writes use `github.com/google/renameio/v2` (including pending files for `index.html`).
- Logging uses `github.com/UNO-SOFT/zlog/v2`; callback/walk contexts carry the logger via `zlog.SFromContext`.
- Errors from DokuWiki API calls uniformly go through `dokuwiki.CheckResponse(resp)`.
- In the DokuWiki API, page/media IDs are colon-separated namespaces; the dumper treats IDs containing `:archiv` as archived and skips them.
- `.gitignore` covers `rest/go.*`, `rest/.gitignore`, `.travis.yml`, and `.openapi*`; `rest/gen.go` is tracked source. Untracked local artifacts such as `x.pdf`, `x/`, and `.crush/` are not source.
