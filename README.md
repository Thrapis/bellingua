# bellingua

A local, single-binary translation workbench, like Crowdin, Weblate or Tolgee,
but it needs no Docker, no PostgreSQL and no server. You run one executable on
your laptop and edit in the browser at `http://localhost:7070`. The database
is one SQLite file, and it can be backed up to a VPS that only needs an SSH
account.

It is format-driven, not tied to a product or a toolchain: it imports and
exports **XLIFF 1.2** (markup as locked `<ph>` tags) and **Crowdin CSV**
(`id,source,translation,context`).

## Features

- **Fast at scale.** Measured on a large real project (3,677 files,
  179,947 strings) on a Ryzen 7 4700U:

  | Operation | Time |
  |---|---|
  | Import | 11 s |
  | Re-import (no changes) | 1.4 s |
  | Export | 7 s, byte-identical to the input |
  | Page of 200 strings | 0.5 ms |
  | Substring search | 9–50 ms |
  | Save | 1.7 ms |

  The UI virtualizes the list and the editor, so a 71k-character string
  edits without lag.
- **Editor**:
  - folder tree with progress
  - search, with state / QA / "source changed" filters behind one Filters
    button (active filters show as removable chips)
  - sorting: file order, recently changed, shortest or longest source first
  - markup shown as locked chips you can move but not break
  - live placeholder validation
  - drafts that survive navigation
  - edit history with restore
- **Keyboard-first**:

  | Shortcut | Action |
  |---|---|
  | `Ctrl+Enter` | Save and go to the next string |
  | `Ctrl+Shift+Enter` | Approve |
  | `Alt+↑/↓` | Previous / next string |
  | `Alt+M` | Machine translation |
  | `Alt+Shift+M` | Machine translation with glossary terms |
  | `Ctrl+Shift+C` | Copy the source |
  | `Ctrl+1…9` | Insert placeholder N |
  | `Ctrl+Shift+G` | Add a glossary term from the selection |
  | `Alt+1…5` | Use translation-memory suggestion N |
  | `Ctrl+B` | Show / hide the file tree |

- **Translation memory**, built from your own human translations
  (Translated/Approved):
  - **Duplicates**: saving a string that also appears elsewhere (other files,
    `@male`/`@female` variants) offers "Apply to N identical strings".
    "Show all" first lists them all, each with its context, because the same
    words can mean different things.
  - **Bulk fill**: the Bulk menu's "Fill 100% matches from TM" fills every
    matching string in the current filter; a whole project takes about a
    second.
  - **Fuzzy suggestions**: a Translation memory section shows up to 5 similar
    strings, from 60% up, scored by word-level edit distance. The words that
    differ are highlighted. Click one, or press `Alt+1…5`, to use it.
- **Glossary**:
  - A per-project term list with notes, alternative translations (`a | b`),
    "do not translate" and case-sensitive names.
  - Russian source terms match every noun and adjective form, via the Snowball
    stemmer: «Орбита» also finds «Орбиты» and «Орбитой».
  - Verbs whose stem changes («нажать» / «нажмите») need their own entry.
  - Terms are underlined in the source; hover shows the translation, and
    clicking inserts it.
  - Select a word and press `Ctrl+Shift+G` to add a term.
  - **Word forms**: a term can list its forms with their translations
    («Баумана» → «Баўмана»). "Find forms in the texts" lists the forms the
    project actually uses, with counts and suggested endings. Clicking a
    highlighted form and the glossary MT suggestion then insert the matching
    translation. Forms also match where the stemmer alone would miss them.
  - The Glossary page supports search, editing, and CSV import/export
    (`source,target,note,dnt,case_sensitive,forms`; forms as
    `Баумана=Баўмана; Бауману=Баўману`).
- **QA checks**, run on every save and import:
  - placeholder mismatch
  - empty translation
  - leading/trailing whitespace
  - trailing punctuation
  - numbers
  - double spaces
  - unbalanced brackets and quotes
  - translation identical to the source
  - forbidden letters (letters the target alphabet lacks; a default is set
    for some target languages)
  - length ratio
  - glossary terms not translated as agreed. The check tolerates target
    inflection, and the whole project is rechecked automatically in the
    background after glossary edits.
- **Machine translation on demand**, fully offline, through the bundled
  Lingvanex CTranslate2 server (`third_party/lingvanex-server`):
  - `bellingua serve` starts it in the background and stops it on exit, even
    after a crash. The editor is usable while it loads.
  - If a server is already running on the port, it is reused.
  - Markup is masked as `§N§` sentinels. If they come back broken, bellingua
    translates the text fragment by fragment instead.
  - When the source contains glossary terms, a second suggestion hides them
    from the model and inserts the agreed translations (in dictionary form, so
    check the endings). `Alt+Shift+M` applies it.
  - While the Machine translation section is open, each string is translated
    as soon as you stop on it; collapse the section to turn that off.
  - Batch MT runs over any filter as a background job.
- **Re-import merge.** A new source update or MT run never overwrites human work:
  - Changed sources are flagged for review.
  - Strings that disappeared become obsolete; they are hidden, not deleted.
- **Other languages as reference** (e.g. existing official translations into
  other languages):
  - Shown read-only in the "Other languages" section, which loads only while
    it is open. Click a text to copy it into the editor.
  - A text made from a different source is marked outdated.
  - Import one with the Import dialog ("Other language") or
    `bellingua import -project my-app -in xliff-en -extra`. Remove it from
    the project card.
  - Expected input: an XLIFF tree laid out exactly like the main import, with
    the same paths, the same ids and the same `<source>`. The language's text
    goes in `<target>`, and `<file target-language="en">` names the language.
- **Backups**:
  - `VACUUM INTO` snapshot, zstd, then upload to a local folder and/or SFTP.
  - Written under a temp name and renamed; the newest N are kept.
  - Automatic every 15 minutes when there were edits, and on exit.
  - About 18 MB for a 180k-string project, because the search index is
    rebuilt on restore instead of shipped.

## Quick start

Download or build `bellingua.exe` and double-click it. The editor opens in
your browser, and the console window shows the log; close it to stop
bellingua. Double-clicking again while it runs just opens the editor again.
Started this way, bellingua keeps `bellingua.db` (and reads `bellingua.yaml`)
in the exe's folder. Import your files from the project menu.

From a terminal, the same works with explicit commands:

```powershell
bellingua import -project my-app -in "C:\path\to\xliff"
bellingua serve -open
```

A typical round trip, with your own tools extracting the strings to XLIFF and
putting the translations back:

```powershell
bellingua import -project my-app -in xliff               # once; re-run after a source update or MT pass
bellingua serve -open                                    # translate, review, approve
bellingua export -project my-app -out xliff-out          # -min-state translated|approved to filter
```

Import and export are also available from the web UI (project menu). Paths are
paths on the machine running bellingua.

## Configuration

Copy `bellingua.example.yaml` to `bellingua.yaml` (read from the working
directory, or pass `-config`). It sets the DB path, the listen address, the MT
providers and the backup targets. Every command also accepts `-db`.

### Project order

Drag a project card by its grip (or use Move up / Move down in its menu) to put the
projects in the order you like; it is remembered. New projects go last.

### Settings in the app

The gear on the home page opens **Settings**: the backup targets, interval and
kept snapshots, which projects to back up, the Crowdin API address and the log
level. Saving writes `bellingua.yaml` (its comments stay) and applies the backup
and Crowdin settings at once; the log level needs a restart. Tokens are never
shown or written there: they stay in the file or the environment.

**Backing up only some projects** (`backup.projects`, a list of names; empty = all):
a snapshot then holds just those projects, with nothing of the others left in the
file. Restoring it replaces the whole database, so `bellingua restore` refuses
until you add `-allow-partial` (the current database is kept as `.bak`).

### Crowdin projects

A project can be copied from a Crowdin project and pulled again later (nothing
is ever sent to Crowdin). Create a personal access token on Crowdin with
**read-only** scopes (Languages, Projects: Source files & strings,
Translations) and put it in `crowdin.token` of `bellingua.yaml` or in the
`BELLINGUA_CROWDIN_TOKEN` environment variable. Then use "Copy from Crowdin"
on the home page, or `bellingua crowdin -project P -remote 123` (the id is in
the project's Tools → API). Crowdin Enterprise: give the organization. Plural
strings are skipped for now.

The Firefox crowdin-helper extension can read the result from
`GET /api/crowdin/lookup?project=<identifier>&text=<source>` (exact then fuzzy
matches) or `GET /api/crowdin/lookup.json?project=<identifier>` (the whole
vocabulary, revalidated by ETag); both answer extension origins only.

### Backup to a VPS

1. Create an SSH user on the VPS and authorize an **unencrypted** key for it.
   ssh-agent is not used.
2. Run `ssh user@vps` once, so the host key lands in `~/.ssh/known_hosts`.
3. Set `backup.sftp` in `bellingua.yaml`. Nothing needs to be installed on the
   VPS.

Or, if the VPS runs [go-data-server](https://github.com/Thrapis/go-data-server),
set `backup.data` (`url`, `app`, and the app's token in `token` or in the
`BELLINGUA_DATA_TOKEN` environment variable). Each snapshot is one upload, so
it must fit the server's `DATA_MAX_BODY` (default 50 MiB); a larger one fails
with a 413 that says so. Prefer an `https://` URL: the token is sent as a
bearer header.

Useful commands:

```powershell
bellingua backup                 # snapshot now
bellingua backup -list           # list snapshots on every target
bellingua restore                # latest snapshot from the remote target (or -target dir|sftp|data); stop the server first
bellingua restore -from bellingua-20260925-204019.db.zst
```

`restore` checks the snapshot's integrity, rebuilds the search index, and
keeps the previous database as `bellingua.db.bak`.

Backups use `.bellingua-backup-tmp/` beside the database for scratch files.
Bellingua removes them when the backup returns and checks for abandoned work
at server startup and before each backup. Finished backups stay at their
configured destinations.

## Commands

| Command | |
|---|---|
| *(no arguments)* | `serve -open` with the data in the exe's folder (a double-click) |
| `serve [-listen addr] [-open]` | web editor + API; if bellingua already runs there, `-open` just opens it |
| `import -project P -in DIR [-format xliff\|crowdin-csv] [-source-lang en -target-lang de]` | import or re-import a tree; creates the project if needed (languages default to the XLIFF header) |
| `crowdin -project P [-remote N] [-org O] [-target be]` | link a project to a Crowdin project (created if missing) and pull it; without `-remote` it pulls the remembered link |
| `export -project P -out DIR [-format …] [-min-state mt\|translated\|approved]` | export a tree mirroring the import |
| `qa -project P` | recompute QA for all units (after changing checks) |
| `backup [-list]`, `restore [-from NAME] [-target dir\|sftp\|data]` | see above |
| `projects` | list projects with progress |
| `mcp [-listen addr]` | MCP server over stdio, relayed to a running `serve` (see below) |

## AI agents (MCP)

`serve` also answers the [Model Context Protocol](https://modelcontextprotocol.io)
at `/mcp`. An agent can then list and search strings, read them with their
QA issues, glossary terms, TM matches and other languages, run MT, save
translations and edit the glossary. A translation the agent saves is marked
`ai` in the history. The agent can revise its own translation, but it never
overwrites a string that a human translated or approved. Import, export, bulk changes, settings and backups stay in the UI.

bellingua must be running. Claude Code (or any client that speaks HTTP):

```powershell
claude mcp add --transport http bellingua http://127.0.0.1:7070/mcp
```

Clients that start their MCP servers as processes (Claude Desktop's
`claude_desktop_config.json`) use the stdio relay:

```json
{ "mcpServers": { "bellingua": { "command": "C:\\path\\to\\bellingua.exe", "args": ["mcp"] } } }
```

## Machine translation setup

The translation server is Python and needs two packages. Its models (about
310 MB) are not in git, so copy them into `third_party/lingvanex-server/`
(one `<src>_<tgt>/1/…` folder per language pair, e.g. `en_de/1/…`):

```powershell
py -m pip install -r third_party/lingvanex-server/requirements.txt
```

That's all: `serve` runs it. Its state is shown in the Machine translation
section, and `GET /api/info` returns it as `mtServer`. Details and tuning are
in `third_party/lingvanex-server/README.md`.

## Building

You need Go 1.25+ and Node 20+.

```powershell
scripts\build.ps1        # or scripts/build.sh — npm build, copy to internal/ui/dist, go build
```

For development, run the API and the Next dev server side by side. The dev
server proxies `/api` to the Go server.

```powershell
go run ./cmd/bellingua serve          # :7070
cd web; npm run dev                   # :3000
```

Test with:

```powershell
go test ./...
```

For benchmarks against a real DB, set `BELLINGUA_BENCH_DB=path\to.db` and run:

```powershell
go test -bench . ./internal/store
```

## Releasing

Push a version tag:

```powershell
git tag v0.1.0
git push origin v0.1.0
```

The `release` workflow then builds the UI, runs the checks and tests, and
publishes a GitHub release through GoReleaser (`.goreleaser.yaml`). The release
has an archive for Windows (zip), Linux and macOS (tar.gz), on amd64 and
arm64, plus `checksums.txt`. Each archive holds the binary (UI embedded,
version stamped, see `bellingua version`), this README, the licenses,
`bellingua.example.yaml` and the MT server's scripts, without models. A tag
like `v0.2.0-rc.1` makes a pre-release.

## License

[MIT](LICENSE). The Lingvanex models used for machine translation are not
part of this repository and come with their own terms.
