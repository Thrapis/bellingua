# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A local translation workbench (a Crowdin/Weblate replacement for one person). A
single Go binary serves a JSON API and an embedded, statically exported Next.js
UI over one SQLite database. It exchanges data with external tools only
through files: XLIFF 1.2 and Crowdin CSV. The offline MT server is bundled in
`third_party/lingvanex-server`.

**Runtime performance is the main non-functional requirement.** Every list,
search and save must stay instant on ~180k units and on strings up to 71k
chars. Check changes to hot paths against the benchmarks.

## Commands

```bash
go build ./... && go vet ./... && go test ./...
gofmt -l .                                   # must print nothing
BELLINGUA_BENCH_DB=path/to.db go test -run x -bench . ./internal/store   # real-corpus benchmarks

scripts/build.ps1   # (or build.sh) npm build in web/ -> copy web/out to internal/ui/dist -> go build bin/bellingua.exe
cd web && npx tsc --noEmit && npx eslint .   # frontend checks
cd web && npm run dev                        # :3000, proxies /api to 127.0.0.1:7070 (BELLINGUA_API overrides)
git tag vX.Y.Z && git push origin vX.Y.Z     # release: .github/workflows/release.yml -> GoReleaser (.goreleaser.yaml)
```

Run without arguments (a double-click), bellingua `chdir`s to the exe's
folder and runs `serve -open`. `serve` first checks `/api/info` on its
address, and if bellingua already answers there, `-open` just opens that
instance. Errors wait for Enter only when the process owns its console
(`console_windows.go`), so terminal use never blocks.

The Windows exe icon comes from `cmd/bellingua/rsrc_windows_*.syso`, which
`go build` links automatically. They are generated from
`cmd/bellingua/winres/` (small design at 16–48 px, detailed one from 64 px)
and committed. They don't update themselves: regenerate them after changing
any icon PNG, or the exe keeps the old icon:
`cd cmd/bellingua && go run github.com/tc-hib/go-winres@v0.3.3 make --in winres/winres.json --out rsrc --arch amd64,arm64`.

`web/go.mod` exists only so `./...` skips `web/node_modules` (one npm package
ships Go files). Don't remove it. `internal/ui/dist` holds the embedded build
output and is gitignored except `.gitkeep`. Without a UI build, the server runs
API-only and `/` explains how to build.

## Working rules

The global rules (`~/.claude/CLAUDE.md`) apply. This project adds:

- **Never touch:**
  - `bellingua.db*` is the real corpus. Tests use fixtures or a temp DB; only the benchmarks read it,
    through `BELLINGUA_BENCH_DB`, and read-only.
  - Existing migration files. Add a new migration instead.
- **Invariants as tests.** Go/TS `splitTarget` parity, the XLIFF byte-identical round trip and
  `source_hash` kept current should end up as tests, not just prose.
- **Hot paths.** If you touch list/search/count queries, `Filter.where`, the importer or `tm`,
  run the relevant benchmark and `EXPLAIN QUERY PLAN` and report the numbers.
- **Checks** are the ones in Commands: Go build, vet, test, `gofmt -l`; web `tsc --noEmit`, `eslint`.

## Architecture

### Store (`internal/store`)

- **Connections.** `W` is a single writer connection with `_txlock=immediate`.
  `R` is a read-only pool of NumCPU connections. WAL mode means readers never
  wait on writes. All writes go through `Store.Write`, which bumps an in-memory
  `Rev`. `Rev` backs the HTTP ETags on projects, tree and count, so any write
  invalidates them.
- **Schema** (`schema.sql`, migration 1).
  - `units.source` and `units.target` are plain strings. They are used for FTS,
    search and export.
  - `*_pieces` is a compact varint blob with the code/text split
    (`model.EncodePieces`). It is NULL when a string has no codes.
  - `target IS NULL` means untranslated.
  - `obsolete=1` units are hidden everywhere and never deleted.
- **Triggers** keep two things in sync with `units`:
  - the denormalised per-file counters in `files` (`total`, `n_mt`,
    `n_translated`, `n_approved`, `n_err`, `n_warn`)
  - the FTS5 `trigram` index `units_fts` (external content, source + target)

  `BeginBulk`/`EndBulk` drop the triggers and rebuild FTS, counters and
  `ANALYZE` in one pass. Only a *fresh* import uses bulk mode; a re-import
  keeps the triggers, because few rows change.
- **List queries**:
  - Keyset paging, never OFFSET. `store.Sort` picks the order:
    - file order uses `(project_id, file_id, ord)`
    - `updated`, `short` and `long` use the partial indexes `units_updated`
      and `units_len` (migration 3)
  - `Cursor{A, B}` is opaque to clients. For expression orders the cursor
    condition is spelled `a >= x AND (a > x OR b > y)`, because SQLite
    ignores a row-value range on an expression index.
  - `Filter.where` must spell `state < 2` and `qa <> 0 AND obsolete = 0`
    exactly, or the planner ignores the covering partial indexes `units_todo`
    and `units_qa`. Check `EXPLAIN QUERY PLAN` if you touch it.
  - `Count` without a query/QA/changed filter is answered from the `files`
    counters.
- **Search**: queries of 3+ characters use FTS trigram (Unicode
  case-insensitive, so Cyrillic works). Shorter ones use a case-sensitive
  `instr` scan. Key and context search always use `instr`.
- **Search fields**: `Filter.In` is a comma list (`source,target,key,context,
  lang:<code>`; `both` = `source,target`, the default); a unit matches when
  any field does (`Filter.where` ORs the clauses). `lang:<code>` searches a
  reference language through `unit_langs_fts` (migration 9, a plain trigram
  FTS5 table because `unit_langs` has no rowid; no triggers: `LangWriter.Finish`,
  `DeleteProjectLang` and `DeleteProject` maintain it, and the backup strips
  and rebuilds it like `units_fts`). Under 3 characters it falls back to `instr`.
- **Regex and NOT** (`Filter.Regex`, `NotQuery`, `NotIn`; MCP `regex`/`notQuery`/`notIn`,
  HTTP `regex=1`/`nq`/`nin`): with `Regex` both queries are patterns of
  `internal/rx`, Go RE2 whose ``, `\B`, `\w`, `\W` follow Unicode (Go's are ASCII-only) and
  count an apostrophe between letters as part of the word. RE2 has no look-around, so each ``
  becomes an empty group whose position is checked after the match (`rx.go` explains the limit).
  Matching runs in SQL through the `rx(pattern, text)` function (`store/rxfunc.go`, compiled
  patterns cached). A pattern with a literal of 3+ characters that every match contains
  (`Regexp.Literal`) is first narrowed through `units_fts`; one without scans every unit the
  rest of the filter leaves (about 200 ms for a rare pattern on 180k units, the benchmarks
  `BenchmarkRegex*`). `NotQuery` is `AND NOT coalesce(<same condition>, 0)` through the same
  `match` builder, so a unit with no translation "does not contain" anything. A broken pattern is
  `Filter.Validate`'s error (400). `Count` skips the `files` counters when `NotQuery` is set.
  `replace_in_targets` with `regex` uses the same package: `find` is a pattern, `replace` a
  template (`$1`, `${name}`); empty matches are ignored.
- **History group** (`Filter.Batch`, HTTP `batch=`; the History page's Editor link on each group): units a
  group changed, keyed as `HistoryBatch.Key` (a `NewBatch` id `kind-unix-hex`, an import's `import-unix`, or
  `origin@hour` for one-by-one saves). An `IN (SELECT unit_id FROM history ...)` with `old_state IS NOT NULL`
  and an `at` range from the key (`batchSpan`), so `history_proj` narrows it; `Count` skips the `files`
  counters. About 25 ms for a 4,205-unit bulk group, 5 ms for an hourly one (`BenchmarkListBatch*`). The editor
  shows it as a removable chip and does not restore saved filters when a link brings one.
- **Orders** (`store.Sort`): besides file order, `updated`/`old`
  (`units_updated`), `short`/`long` (`units_len`), `tshort`/`tlong`
  (`units_tlen`, partial on `target IS NOT NULL`, so untranslated units are left
  out) and `status` (`units_status`: state, then file order; its cursor packs
  `file_id<<32|ord`). `TestListOrdersUseIndexes` checks each plan.
- **Project order**: `projects.position` (migration 11, backfilled in name order). `Store.Projects` sorts
  by `position, name`; `CreateProject` appends at `max+1`; `SetProjectOrder` (`PUT /api/projects/order`,
  `{ids}`) puts the listed ids first and keeps the rest after them, refusing unknown or repeated ids.
  The home page drags with native HTML5 drag and drop from a handle (no library) and has Move up/down.
- **List rows** carry previews cut to `PreviewRunes`; full texts come from
  `GET /api/units/{id}`.

### Codes / placeholders

A string is a sequence of `model.Piece`s, each either text or a code (markup
that must survive unchanged). The editor and API exchange **plain strings**;
the pieces are recovered with `model.SplitTarget`:

- Source codes are located in the target, longest first, each used as often as
  it occurs in the source.
- A mismatch returns `*model.CodeMismatch`. The API answers it with 422, unless
  `force` is set.
- `web/lib/pieces.ts#splitTarget` is a line-for-line port used for instant
  client-side validation. Keep the two in step.
- The CodeMirror chip decorations (`components/target-editor.tsx#buildChips`)
  use the same matching rules.

### Import / export

- **Import** (`internal/importer`): NumCPU parser goroutines feed one writer
  inside one transaction. QA masks are computed in the parsers. Merge rules
  are documented at the top of `importer.go`; never let MT overwrite state
  `translated`/`approved`.
- **XLIFF** (`internal/formats/xliff`): export must stay **byte-identical**
  to the imported files for unchanged data. The real-corpus check: import an
  XLIFF tree, export it, `diff -r` shows 0 differences.
- **Extra languages** (`importer/langs.go`, `store/langs.go`, `api/langs.go`,
  migration 6) are reference texts (e.g. en) next to the main target.
  - **Input contract**: an XLIFF tree laid out exactly like the main import.
    It has the same paths (locale folders included), the same `trans-unit`
    ids, the same `<source>` and the language in `<target>`.
    `<file target-language>` names it. Producing it is the upstream tool's
    job; bellingua never maps locale folders.
  - **Storage**:
    - `project_langs` has a `locked` column (always 1 for now; it becomes
      the switch once extra languages are editable).
    - `unit_langs` is `WITHOUT ROWID`, keyed `(unit_id, lang)`, with no FTS or
      counters, so none of the hot paths change.
    - `unit_langs.source_hash` vs `units.source_hash` flags a text made from
      an older source as outdated.
  - **Import**:
    - It matches by (path, key) and never creates units.
    - A re-import replaces the language.
    - It refuses the project's own languages and mixed trees.
    - About 8 s for 180k texts (3 s on re-import).
  - **UI**: `GET /api/units/{id}/langs` is separate from the unit GET. The
    "Other languages" section queries it only while open (`usePanelOpen`),
    and the section is hidden when the project has no extra language.

### QA (`internal/qa`)

- Each check is one bit in `units.qa`. `qa.Errors` (placeholders, empty)
  drives `n_err`; the other bits drive `n_warn`.
- Details are recomputed on demand (`Runner.Run`) and not stored.
- Per-project config lives in `projects.settings`. The API caches one `Runner`
  per settings value.

### Settings in the UI (`api/settings.go`, `config/patch.go`)

- **Storage**: `bellingua.yaml` itself. `config.Patch` edits it through yaml.v3 nodes (comments, other
  keys and their order stay), writes a temp file, loads it as validation and only then renames it over
  the original; an invalid result leaves the file untouched. Dotted keys; nil/empty removes a key and
  a parent left empty. `GET/PUT /api/settings` (`Server.SetConfigPath`, `Server.config()` under `cfgMu`).
- **Live**: only the backup and Crowdin parts of the config are taken over by the running server
  (`backup.Manager.Reconfigure`: swaps targets, Loop restarts its timer, refused with `ErrRunning`
  during a backup). `logLevel` is saved but reported in `restartRequired`; listen and db are read-only.
- **Secrets** (`crowdin.token`, `backup.data.token`) are never returned or written; the API reports
  `tokenSet`. Turning the data or sftp target off removes its whole section, a token in it too.
- **Backup project choice** (`backup.projects`, names): `snapshot` takes `only`; `keepProjects` runs on
  the `VACUUM INTO` copy: `Store.DeleteProjects` (one transaction), meta `backup_partial` (kept names),
  `VACUUM` so nothing of a left-out project stays in the file. `RestoreScoped` refuses a partial
  snapshot (`PartialError`) unless allowed (`restore -allow-partial`), and then drops the marker.
  The automatic trigger is still the global `Rev`: an edit in an unchosen project also starts a backup.

### Glossary (`internal/glossary`, `store/terms.go`, `api/terms.go`)

- **Storage**: terms live in `terms` (migration 2). Every change bumps
  `projects.gloss_rev`; the API caches one compiled `glossary.Glossary` +
  `qa.Runner` per project, keyed by QA settings and `gloss_rev`.
- **Source matching**: Russian source words are Snowball-stemmed
  (`kljensen/snowball`, stems memoised process-wide). Other languages compare
  lower-cased words.
  - Tokens come only from text pieces, so markup never matches.
  - Multi-word terms match consecutive words; the longest term wins.
  - Match offsets are **UTF-16**, because the UI slices JS strings with them.
- **Target check**: target words are not stemmed, so a target word counts as
  present when some translation word starts with `prefixOf(word)` (drops up to
  2 letters, keeps ≥ 4). `ё`/`е` and `ў`/`у` are folded.
- **Word forms** (`Term.Forms`, `terms.forms` JSON, migration 5): source form
  → translation pairs; `target` stays the base form.
  - Snowball does not always give a name's forms one stem («Бауман»,
    «Баумана» → `баума`, «Бауману» → `бауман`), so every form is also a match
    entry of its term.
  - `targetFor` picks the text to insert for an occurrence: DNT → the
    occurrence, else the matching form (`normPhrase` lookup), else the first
    alternative, always with the occurrence's capitalisation (`matchCase`).
    `Match.Insert` / the unit's `terms[].inserts` carry it to the UI.
  - `QA` accepts form translations too.
  - `GET /api/projects/{pid}/terms/forms?source=` (`store.TermForms`) lists
    the forms found in the project's sources: FTS on `SearchKey`, then
    `FormCounter`, which matches loosely (a prefix, at most 3 letters longer)
    because the user reviews the result.
  - CSV column `forms`: `Баумана=Баўмана; Бауману=Баўману`.
- **MT with terms** (`glossary/pin.go`): `POST /api/units/{id}/mt` also
  returns `glossary`, a second translation run in parallel where `Pin` turned
  each term occurrence into a code piece (a private-use token), so the MT
  masking hides it from the model; `Unpin` splits those codes back into the
  agreed text from `targetFor`. Matches crossing markup are not pinned.
  Batch MT stays unpinned.
- **QA**: the check is bit `qa.Terms` (warning), and new bits go last. Term
  edits trigger a debounced (2 s) project QA recheck job.
- **`RecheckQA` performance**: masks are computed on all cores. More than 2000
  changed masks are written in one transaction with the counter trigger
  dropped, then the files are recounted.

### Translation memory (`internal/tm`, `store/tm.go`, `api/tm.go`)

- **Scope**: only human translations (state ≥ translated) are TM.
- **`same=<unitId>`** is a list filter for every string with that unit's
  source, used by "Show all" next to "Apply to N". It also relies on the
  hash index.
- **Exact matches, duplicates and bulk fill** use `units.source_hash`
  (FNV-64a of the plain source; migration 4 backfills it in Go through a
  `migration.post` hook). They always compare `source` too, so a hash
  collision is harmless.
- **Keep the hash current**: anything that writes `units.source` (today only
  the importer) must also write `source_hash = store.SourceHash(...)`.
- **Fuzzy matches** come from `tm.Manager`, a per-project in-memory inverted
  word index:
  - built lazily from `store.HumanUnits` (about 1.3 s for 180k units)
  - updated in place by `saveUnit` / `propagate`
  - `Invalidate`d after bulk state changes, imports, TM fill and project
    deletion
  - postings may go stale; `Search` re-checks them against current words
  - score = word-level Levenshtein, 60–99% (100 is reserved for an identical
    plain source)
- **Writes**: TM writes go through `SaveUnit` with `Origin: "tm"` and
  `IfBelow: Translated`, so they never overwrite human work.

### MT (`internal/mt`)

- `Chain` tries providers in order.
- Before translating, a string is split at codes containing line breaks.
  Inner code runs become `§N§`, and leading/trailing codes are never sent. If
  the sentinels come back broken, each fragment is translated separately.
- **Lingvanex server**: `third_party/lingvanex-server` is a local CTranslate2
  server.
  - Only its scripts are in git; the models are gitignored.
  - Its decoding params (`BEAM_SIZE`, `LENGTH_PENALTY`, `COMPUTE_TYPE`,
    `MAX_DECODING_LENGTH`) are the user's to lock; never change them. Only
    `INTER_THREADS` / `INTRA_THREADS` may be tuned.
  - It reads `LINGVANEX_HOST` / `LINGVANEX_PORT` from the environment.
- **Supervisor** (`internal/mtserver`): `serve` runs the server.
  - `Start` does not block. `Status` is starting / ready / external / failed
    / off, and is exposed as `/api/info` `mtServer`.
  - MT endpoints answer 503 with a readable reason while it isn't ready.
  - One goroutine owns `cmd.Wait`, and a crash's last stderr lines become the
    status message.
  - On Windows a job object with `KILL_ON_JOB_CLOSE`, and on Linux
    `Pdeathsig`, kill the server if bellingua dies. `Stop` uses `taskkill /T`
    or a process-group SIGTERM.
  - Tests run the test binary itself as a fake server (`FAKE_SERVER`).
- Batch jobs save with `Save.IfBelow`, so a unit a human edited meanwhile is
  skipped.

### Backup (`internal/backup`)

- Snapshot steps:
  1. `VACUUM INTO` a temp file on a separate connection, which doesn't block
     the editor.
  2. Empty the FTS index in the copy (it is half the DB) and set
     `meta.fts_stripped`.
  3. Compress with zstd.
  4. Upload each target under a `.part` name, then rename.
- Restore rebuilds FTS when that flag is set.
- Targets: `LocalDir`, `SFTP` and `DataServer`. SFTP uses key auth and
  `known_hosts` only. The test server is an in-process SSH server with
  `sftp.InMemHandler`.
- `DataServer` talks to a go-data-server app (`PUT/GET/DELETE /api/{app}/{key}`,
  bearer token from `backup.data.token`, else `$BELLINGUA_DATA_TOKEN`, resolved
  in `config.Load`). A PUT is atomic, so there is no `.part` rename. One
  snapshot is one upload, capped by the server's `DATA_MAX_BODY`; a 413 says
  so. Tests use an `httptest` fake of that API.
- `Manager.Loop` backs up on an interval when `Rev` changed, and once more on
  shutdown.

### API (`internal/api`)

- stdlib `ServeMux` patterns, with gzip via `gzhttp` (level 1; SSE excluded).
- Long operations (import, export, MT batch, QA recheck, backup) are `Jobs`.
  The UI follows them over `GET /api/jobs/events` (SSE of the whole job list,
  sent on change).
- `spa()` serves the export:
  - `/editor` resolves to `editor.html`, and unknown paths fall back to
    `index.html`.
  - `_next/static` is served as immutable.

### MCP (`api/mcp.go`, `cmd/bellingua/mcp.go`)

- **Endpoint**: `/mcp` in `serve` (Streamable HTTP, official
  `modelcontextprotocol/go-sdk`). The tools live in package `api` and call the
  same cores as the HTTP handlers (`save`, `tmMatches`, `translateUnit`,
  `propagateFrom`, `addTerm`/`editTerm`/`removeTerm`, `startQA`,
  `treeChildren`, `filterLists`, `parseCursor`). A new write path belongs in
  such a core, so the TM index, QA and `glossaryChanged` stay in step.
- **Agent view**: tools exchange plain strings plus a `codes` list, and state and
  QA ids as names, not the UI's piece arrays and masks.
- **Write guard**: `save_translation` saves with `Origin: "ai"` and
  `IfBelow: Approved`, and only accepts the states `translated`/`mt`. It may
  overwrite anything below approved, including a human's translated text (the
  old text stays in the unit's history), but never an approved unit; the user
  demotes units with Bulk "Reset to machine" or "Un-approve" in the UI.
  `save_translations` is the batch form (max 200 items `{id, target?, state?}`,
  more is an error): each item runs through the same `s.save` core on its own,
  so one failing item (code mismatch, approved, unknown id) never aborts the
  rest. An item without `target` keeps the current text and sets the state
  (the "mark a good MT line reviewed" case; a unit with no text is an item
  error). It returns compact `{id, ok, error?, qa}` results, not units.
- **`replace_in_targets`** (`api/mcp_replace.go`) is for terminology sweeps
  after a term decision: `pairs` `[{find, replace}]` (1-50, in order, plain
  strings; `ignoreCase`, `wholeWord` with Unicode letter/digit boundaries and
  apostrophes inside words) over the plain target with codes inline. **It is a
  dry run unless `dryRun=false`**, and the agent should run the dry run first.
  - Candidates come from `s.st.List` with the ordinary filter (default
    `states` mt+translated, `in` target; a single pair with no query searches
    for its find text; several pairs need a query, dir or file). Pages are cut
    to the remaining budget, so `limit` (default 500, max 2000 matching units)
    and the `next` cursor stay exact; `Filter.where` is untouched.
  - Each change goes through `s.save` (origin `ai`, `IfBelow: Approved`, state
    kept). A replacement that breaks the codes is refused for that unit only
    (checked in a dry run too); approved units are counted as `skipped`.
  - Result: `{dryRun, matched, changed, skipped, failed, approvedMatches,
    pairs, samples (10, cut to ~300 runes around the change), matches,
    failures (50), sweepId, next}`.
  - `preserveCase` (`matchCase`): the replacement takes the case of each match
    (ALL CAPS, Capitalised, lower; mixed case is inserted as written).
  - `full` adds `matches`, every matched unit as `{id, before, after,
    approved}` (at most `limit` units). `approvedMatches` counts matches inside
    approved units. `pairs` is per pair `{find, units, occurrences,
    alreadyHave}`: `alreadyHave` is set only for a non-regex pair that matched
    nothing, and counts the units in scope that already contain its
    replacement ("already done" vs "typo in find").
  - A real run saves under one history batch `sweep-<unix>-<hex>` and returns it
    as `sweepId`. **`revert_sweep`** (`api/mcp_revert.go`, also a dry run by
    default) restores `old_target` (via `store.BatchChanges`, which scans the
    project's history rows for the batch) for each unit that still holds exactly
    the text the sweep wrote; units edited again or approved since are
    `skipped`. Only `sweep-` ids are accepted; the revert is itself saved with
    origin `ai` under a `revert-` batch and is not revertible.
- **Several pairs without a query**: the candidates are the units whose target
  matches the alternation of all find texts (quoted unless `regex`, `(?i:...)`
  with `ignoreCase`), so the SQL `rx()` function does the scan (a dry run of two
  pairs over 180k units: about 130 ms); a plain `notQuery` is quoted along.
  `warnings` tells when a plain find with a literal backslash-`n`/`r`/`t`
  matched nothing (that is two characters, not a line break).
- **Finding what changed**: `Filter.UpdatedSince` (`modifiedSince`: `90m`,
  `48h`, a date, RFC 3339 or unix seconds) and `Filter.LastOrigin` (`lastOrigin`:
  `ai|edit|mt|tm|bulk|import`, the origin of the unit's latest history entry,
  looked up per unit through `history_unit`) are on every tool that takes the
  filter; both keep `Count` off the `files` counters. A rare origin scans every
  unit (about 300 ms on 180k).
- **`list_words`** (`api/mcp_words.go`, `store.ScanTexts`): distinct words of the
  filtered targets (or sources) with counts, from the text pieces only (codes
  never count). A word is letters, digits and marks, with a single apostrophe or
  hyphen between two of them; case folded unless `caseSensitive`; `skipNumbers`
  drops words with no letter (00012) and `script` keeps `cyrillic`, `noCyrillic`
  or `mixed` (Cyrillic plus another script's letter, a Latin look-alike) words,
  applied before counting so `total` and `maxCount` see only what is left; ranked by
  count then alphabet (or `alpha`), `minCount`/`maxCount`, `limit` (max 2000)
  and `offset` (recomputed per call). About 0.8 s for all 183k targets.
- **`export_units`** (`api/mcp_export.go`, `store.ExportUnits`) writes the filtered
  units, whole texts with codes inline, to a TSV (`id state updated path key
  source target`; backslash, tab and line breaks are escaped as two-character
  sequences: backslash-backslash, backslash-t, backslash-n, backslash-r).
  The agent gives a file *name* only (`[A-Za-z0-9._-]`, `.tsv` or `.txt`, no
  Windows device names); the file is written under `exports/` next to the
  database through a temp file and a rename, replacing the same name. About
  0.5 s and 55 MB for the whole corpus. `list_units` `full=true` gives whole
  texts for a page (at most 50 rows).
- **Reference texts in lists**: `list_units` takes `langs` (e.g. `["uk","en"]`)
  and adds `refs {lang: text}` (cut to `PreviewRunes`, `refsTruncated`) to each
  row via `store.UnitLangsFor`, one `unit_langs` PK query per page that leaves
  the list query and `Filter.where` alone (about +1.5 ms for 200 rows, two
  languages, on the 180k corpus).
- **Glossary tools** are full CRUD. Import, export,
  bulk changes, settings, batch MT, TM fill and backup are deliberately not
  tools.
- **Guards**: the SDK refuses a non-local `Host` (DNS rebinding), and
  `http.CrossOriginProtection` refuses cross-site browser requests.
- **`bellingua mcp`**: a stdio relay for process-based clients. It connects as
  a client to a running serve's `/mcp`, mirrors its tools and forwards calls.
  It never opens the DB. It reports errors without `fail()`'s "Press Enter",
  which would read the client's stdin.

### Crowdin link (`internal/crowdin`, `api/crowdin*.go`, `store/links.go`)

- **Client** (stdlib `net/http`, Crowdin API v2): reads project, files, strings,
  translations and approvals of one target language, paged by 500, a 429 retried
  with `Retry-After`; `Push` is its only write. Validation answers (`errors[].error.errors[]`)
  become the error message. Plural strings are skipped and counted. Tests use an `httptest` fake.
- **Token** only from `crowdin.token` / `$BELLINGUA_CROWDIN_TOKEN`, never in the DB or an
  API answer. The request never names the host: crowdin.com, or
  `{organization}.api.crowdin.com` (`crowdin.BaseForOrg`), or the config's `baseUrl`.
- **Link**: `project_links` (migration 10: remote id, lower-case identifier, languages,
  `last_pull`). A pull is the job `crowdin-pull`; `importer.ImportFiles` runs the same
  `writeAll` as a tree import, so the merge rules above apply unchanged (human work is
  kept). Files are stored as `crowdin-csv`; a unit's key is the Crowdin identifier,
  `id:<stringId>` when empty, `<identifier>#<stringId>` when repeated. A Crowdin
  translation is state translated, approved when it has an approval; Crowdin's
  pre-translation flag is not looked at.
- **Reference languages**: a pull may also read other Crowdin target languages (`refLangs` in the pull/copy
  body; `GET /api/projects/{pid}/crowdin/languages` lists what is on offer and what the project holds).
  `Client.PullWith` reads their translations and approvals for the same keys; `importer.ImportRemoteLang`
  stores them as extra-language texts (`LangWriter`, matched by path and key, source differences marked
  outdated, a language replaced whole each pull). The project's own source/target are refused. The chosen
  languages are not stored on the link: the dialog pre-ticks the ones the project already holds.
- **Crowdin string ids** (`unit_crowdin`, migration 12; a side table so `units` and its hot queries are
  untouched, rows go with the unit by `ON DELETE CASCADE`): every pull (job and CLI) stores each unit's
  string id after `ImportFiles` (`importer.CrowdinIDs`, `Store.SetCrowdinIDs` replaces the project's ids).
  `/api/crowdin/lookup?stringId=<id>` puts the unit pulled as that string first (`stringId` in the match;
  `text` becomes optional), then the text matches without repeating it; `/lookup.json` entries carry `id`.
  The editor shows the id in the side-by-side textarea id (`area-<stringId>_<plural>`). Projects pulled
  before migration 12 get their ids on the next pull.
- **Take newer Crowdin translations** (pull body `takeNewer`, a checkbox in the dialog, off by default and
  not remembered): `Client.TranslationsAt` gives each translation's `createdAt`, `RemoteUnit.At`; with
  `importer.RemoteOptions.TakeNewer` the merge has one more case: a human unit whose text differs from
  Crowdin's and whose `updated_at` is older than `At` takes Crowdin's text and state (approved units too;
  the old text stays in the history as for any re-import change; `Stats.Newer` counts them). An unknown
  time (0), an equal or older one, or a same-text translation changes nothing. Tree imports never do this.
- **Push one unit** (`api/crowdin_push.go`, the editor's Push button): `POST /api/units/{id}/crowdin/push` sends
  the unit's *saved* plain target to its Crowdin string (`unit_crowdin`) in the link's target language.
  `Client.Push` lists the string's translations first and reuses an identical one instead of adding a
  duplicate; an approved unit is approved on Crowdin too (unless already). Each push is recorded in
  `unit_pushes` (migration 13, a side table like `unit_crowdin`, one row per unit) so
  `GET /api/units/{id}/crowdin` (`linked`, `stringId`, `pushed`, `current`, `confirmPush`) tells the
  editor whether Crowdin has the saved text. Crowdin's 400 is a 422 with its reason (a toast). The editor
  asks first unless `crowdin.confirmPush: false` (Settings, "Ask before pushing"; the key is removed when
  turned back on): the prompt is the compare dialog (`compare-dialog.tsx`), Crowdin's text now against the
  saved one, read afresh through `GET /api/units/{id}/crowdin/current` (`Client.Current`: the language
  translations list filtered by `stringIds`, the text a pull would take, approved when the string has an
  approval in the language). Needs the token's Translations scope with write access; pulling stays read-only.
- **Lookup for the crowdin-helper extension**: `GET /api/crowdin/lookup` (project
  identifier + source text; exact via `ExactMatches`, then the `tm.Manager` fuzzy index)
  and `/lookup.json` (every unit with a translation, ETag from `Rev` and `minState`).
  `extensionCORS` answers `moz-extension://`/`chrome-extension://` origins only.

### Frontend (`web/`)

- **Setup**: Next.js 16 app router, React Compiler, shadcn/ui on **Radix**
  (`components.json` style `radix-nova`), TanStack Query and Virtual,
  CodeMirror 6. Read `web/AGENTS.md`: this Next version differs from older
  ones, and its docs are in `node_modules/next/dist/docs/`.
- **Build modes**: `output: "export"` in production only. Rewrites (the dev
  proxy) are incompatible with export, so they are dev-only (`next.config.ts`).
- **URL state**: the editor keeps its state in the URL and writes it with
  `window.history.replaceState` (Next syncs `useSearchParams`, with no
  navigation round trip). `useSearchParams` needs the `<Suspense>` in
  `app/editor/page.tsx`.
- **Saving**:
  - Saves are optimistic: they patch the infinite-query cache, move to the
    next unit, then call `api.saveUnit` directly.
  - Don't switch to `useMutation().mutate` callbacks; they only fire for the
    latest of several quick saves.
  - The units list is `staleTime: Infinity` and is patched, not refetched,
    after saves.
- **Unit panel sections** (TM, MT, Glossary, QA, History) are a Radix
  accordion (`components/panel-sections.tsx`); open sections persist in
  `localStorage` (`usePanelOpen`, owned by `UnitPanel`). While the MT section
  is open it translates each unit shown for 300 ms (a debounce, so Alt+↓
  through strings doesn't queue model runs). `components/ui/accordion.tsx` is edited on purpose: the
  generated inner `h-(--radix-accordion-content-height)` was removed, because
  it froze the height measured at open and clipped content that loads later
  (TM, MT). Keep it removed if you re-add the component.
- **Editor**: one CodeMirror instance for the page's lifetime. `load()` swaps
  in a new `EditorState` per unit, which resets undo but doesn't remount.
  Handlers are read through refs.
