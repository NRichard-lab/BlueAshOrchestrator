# Memories

Memories are files a user keeps: real files with their original names, an
immutable version history and a catalog, in one folder the user chose. The
folder must outlive the app, so nothing about it lives under the install folder
or the app data directory.

Code: `backend/internal/memories` (store), `backend/internal/memories/engine`
(search engine), `backend/internal/service/memories` (daemon service),
`backend/internal/httpd/controllers/memories.go` (API),
`backend/internal/cli/memory.go` (`ao memory`),
`frontend/src/renderer/components/settings/MemoriesSection.tsx` (Settings),
`frontend/resources/installer.nsh` (setup page).

## Status

**Artifacts are not retired yet.** Sessions still write deliverables to their
artifact directory, and the artifact packages, routes, tables and UI are still
the working surface. What links the two today is a bridge: a registered
artifact is copied into Memories, and a session (or its artifacts) cannot be
deleted until its files are in the store. That bridge is a second write path
and is meant to go.

The plan for the cutover is to make a session's deliverable folder the memory's
own folder in the store, so the existing routes delegate to the store, then
delete `sessionartifacts`, `artifactversions` and the `session_artifact*`
tables, and rename the desktop and mobile surfaces. Two things sit outside this
repository: installed mobile builds call the artifact routes, and the control
plane owns `/me/artifact-shares` and cloud-session artifacts.

## The folder

Default `%LOCALAPPDATA%\<product>\Memories` on Windows,
`~/Library/Application Support/<product>/Memories` on macOS,
`${XDG_DATA_HOME:-~/.local/share}/<product>/memories` on Linux. It is a
suggestion: nothing is created until the user chooses.

```
<home>\
  blueash-memories.json   marker: store id, schema version, created at
  README.txt              what this folder is
  datadir.lock            single-writer lock
  catalog\memories.db     SQLite catalog
  library\<scope>\<memory id>\<original relative path>   current files
  versions\blobs\<aa>\<sha256>                            every version
  versions\incoming\      interrupted writes, swept on open
  trash\<memory id>-<time>\   deleted in the app, kept until the trash is emptied
  hindsight\pg0\          the search index (derived, rebuildable)
  logs\                   import reports
```

Where the folder is, is recorded in a per-user pointer outside the install
folder: `HKCU\Software\<product>\Memories` (`HomePath`, `StoreId`) on Windows,
a small config file elsewhere. `AO_MEMORIES_POINTER_FILE` replaces it with a
file, and `AO_MEMORIES_DIR_NAME` changes `<product>`; tests and test-identity
installs use these so they can never open or re-point a real store.

## Rules

- **Nothing creates a store implicitly.** Only `Create` does, and it refuses a
  folder that has anything in it. `Open` and `Locate` need an existing marker.
- **A store that cannot be reached is reported, not replaced.** States:
  `unconfigured`, `ready`, `missing`, `mismatched`, `damaged`, `locked`. While
  the state is not `ready` every Memories route answers
  `503 MEMORIES_UNAVAILABLE` with the reason, and nothing is written elsewhere.
- **The folder may not be where an installer or cleanup reaches**: not the
  install folder, the app data directory, the browser profile, the temp
  directory, or anything containing or inside them.
- **Only the user deletes.** Deleting a memory moves it to `trash\`. Emptying
  the trash is a separate, confirmed action. No uninstall, upgrade or reset
  touches the folder or the pointer.
- **Every write is verified.** Content is hashed while it is copied and again
  after it is written; a mismatch stores nothing.
- **Setup.** The Windows installer's Memories page records the folder a
  first-time user picks (`SetupChoice`). The app creates or adopts the store
  there at its next start, then forgets the choice. Updates, silent installs
  and installs over a configured store never show the page or change the
  pointer.

## Importing artifacts

`ao memory import`, or Settings > Memories, copies the artifacts an earlier
version kept under `<data dir>\artifacts`: current files, version history with
its original numbering and dates, earlier names, the registered flag and the
local share-link records. Attachments keep the artifact id, so a link published
before the import still resolves. The source is only read (the app database is
read from a private copy), every file is hashed at the source and again once
stored, and each imported file is recorded so a second or resumed run copies
only what is missing. Folders whose session is gone from the database are
imported under Recovered.

## Search

Word search over titles, notes, file names and text content is built into the
catalog and always works.

Search by meaning is done by [Hindsight](https://github.com/hindsightai/hindsight)
1.3.1, run by the daemon as a loopback sidecar with its embedded PostgreSQL
inside the Memories folder (`PG0_HOME`). It listens on `127.0.0.1` on a port
chosen at start, behind an API key generated for that run, with MCP off and no
model provider, so nothing a memory contains leaves the machine. Text of library
files is indexed into one knowledge bank per store, tagged by scope. The index
is derived: it can be rebuilt from the library at any time, and a store that has
had an index refuses to start the engine when the database is missing, instead
of letting it create an empty one.

The runtime (Python environment, PostgreSQL binaries, models) is about 2 GB,
roughly ten times the installer, so it is not shipped in it. `ao memory engine
setup`, or Settings, installs it into `MemoriesRuntime\<version>` beside the
default folder. It needs Python 3.11 or newer and downloads from the Python
package index and Hugging Face. It holds no user data.

Not implemented: scheduled `hindsight-admin` backups, learned memory banks
(which need a model provider and per-store consent), indexing of PDF, Office and
media files, and the installer page on macOS and Linux (the app asks instead).

## Testing on Windows

Unit and integration tests are ordinary `go test` and `vitest` runs. Two need
more:

```bash
# The real engine. Point it at a Python environment that has the packages in
# engine.Requirements; without the variable the test is skipped and says so.
AO_MEMORIES_ENGINE_VENV=<venv> AO_MEMORIES_ENGINE_RUNTIME=<cache dir> \
  go test ./internal/memories/engine/ -run TestRealEngine -v

# The real install lifecycle, on test-identity installers (see update-server.md
# for building them). --root must be new, with no space in its path.
node scripts/nsis-memories-harness.mjs --id stat1a --installers <dir> \
  --first 0.99.3 --second 0.99.4 --root D:\MemoriesLab --out <report dir>
```

The lifecycle harness drives the installer wizard, including the Memories page,
starts the daemon the installer put in the install folder, and checks that the
store is created where the user said, stays byte-identical through an upgrade,
an uninstall and an uninstall with `--delete-app-data`, is reopened by a
reinstall without being told where it is, and is reported missing rather than
replaced when its folder is gone. It never opens the desktop window, and
compares every installed app's registry keys, markers, executables and
processes before and after each step.
