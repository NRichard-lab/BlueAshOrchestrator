# Memories

Memories are files a user keeps: real files with their original names, an
immutable version history and a catalog, in one folder the user chose. The
folder must outlive the app, so nothing about it lives under the install folder
or the app data directory.

Memories replaced Artifacts. The files a session keeps are a memory in the
store, and there is no second place they are written.

Code: `backend/internal/memories` (store), `backend/internal/memories/sessionfiles`
and `backend/internal/memories/filehistory` (a session's folder and its version
history), `backend/internal/memories/engine` (search engine),
`backend/internal/service/memories` (daemon service),
`backend/internal/httpd/controllers/memories.go` (API),
`backend/internal/cli/memory.go` (`ao memory`),
`frontend/src/renderer/components/settings/MemoriesSection.tsx` (Settings),
`frontend/resources/installer.nsh` (setup page).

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
  library\sessions\<session id>\...                      a session's memory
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

Settings > Memories shows the exact folder and opens it, and
`ao memory store status` prints it.

## Rules

- **Nothing creates a store implicitly.** Only `Create` does, and it refuses a
  folder that has anything in it. `Open` and `Locate` need an existing marker.
- **A store that cannot be reached is reported, not replaced.** States:
  `unconfigured`, `ready`, `missing`, `mismatched`, `damaged`, `locked`. While
  the state is not `ready` every Memories route answers
  `503 MEMORIES_UNAVAILABLE` with the reason, nothing is written elsewhere, and
  the Memories page says what is wrong and links to Settings.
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

## Where the folder is, and changing it

What the app does about the folder's location, and nothing more:

- **Choose it once.** At setup (the installer's Memories page, default
  `%LOCALAPPDATA%\<product>\Memories`) or, where there is no installer page,
  in Settings > Memories with **Create**.
- **Show it and open it.** Settings > Memories shows the exact folder and opens
  it; `ao memory store status` prints it.
- **Find an existing one.** **Find existing Memories** in Settings, or
  `ao memory store locate <folder>`, points the app at a folder that already
  holds a store: after a reinstall, on another Windows profile, or after the
  folder was moved. It reads the folder's marker and changes only the pointer.

**The app does not move the folder.** There is no command, route or button that
copies or relocates a store. Moving several gigabytes of someone's files, with
their history, across volumes while other programs can write to the destination
is a job the file manager already does, and the user can see and undo. To put
the store somewhere else: close the app, move the folder, start the app, and use
**Find existing Memories**. While the folder is not where the pointer says, the
store is reported `missing` and nothing is created in its place.

Sessions record their folder as a full path inside the store. Every time a
store is opened, including right after **Find existing Memories**, sessions
whose folder is in another copy of the same store, or in a store folder that no
longer exists, are pointed at the store in use
(`repairSessionFolders` in `backend/internal/daemon/memories_wiring.go`). A
folder that belongs to a different store is left alone.

The only copying the app does is the one-time, copy-only migration of files an
earlier version kept (below), which never changes or deletes its source.

## A session's files

A session's deliverables are one memory. Its folder is
`library\sessions\<session id>` in the store; the agent is told that path, writes
there, and marks a finished file with `ao memory keep`. The daemon watches the
folder and records each change as a version in the store's blob area. Archiving
a session with "move its memories to the trash" moves the memory to `trash\`;
deleting a session leaves its memory in place.

What kept the earlier name, and why:

| Kept | Why |
| --- | --- |
| `/api/v1/sessions/{id}/artifacts...` routes and their `artifact*` JSON fields | Installed mobile builds and older desktop builds call them. They read and write the store through `memories.SessionFiles`; there is no other backend behind them. |
| `ao://sessions/<project>/<session>/artifacts/<path>` links and `/artifact-files/` preview URLs | Links already handed out in chats and documents must keep opening. They resolve into the session's memory. |
| `ao artifact ...`, `--artifact`, `--output artifact`, `artifact: true` | Hidden aliases of `ao memory ...`, `--memory`, `--output memory`, `memory: true`, so prompts and scripts written before the rename still work. |
| `session_artifacts*` tables in the app database | Read once by the migration below; nothing writes them. |
| `/me/artifact-shares` and cloud-session artifact routes, `packages/cloud-client` | Owned by the control plane, which is a separate service. Published links and cloud sessions keep working through it; renaming it is that service's change. |
| Component, hook and i18n key names such as `ArtifactsView` | Internal names. Everything a person reads says Memories. |

Build, release and update "artifacts" are a different thing and keep their name.

### Files from earlier versions

At its first start with a ready store, the daemon copies what an earlier
version kept under `<data dir>\artifacts` into the store: current files, version
history with its original numbering and dates, earlier names, the kept flag and
the local share-link records. Attachments keep their id, so a link published
before still resolves. The source is only read (the app database through a
private copy), every file is hashed at the source and again once stored, and
each copied file is recorded so a second or interrupted run copies only what is
missing. A session whose copy completed is then pointed at its folder in the
store; one whose copy did not is left on its old folder, read-only, and tried
again at the next start. Folders whose session is gone from the database are
kept under Recovered. The old folders are never changed or deleted;
`ao memory import` and Settings > Memories run the same copy on request and
report what it did.

## Search

Word search over titles, notes, file names and text content is built into the
catalog and always works.

Search by meaning is done by [Hindsight](https://github.com/hindsightai/hindsight)
1.3.1, run by the daemon as a loopback sidecar with its embedded PostgreSQL
inside the Memories folder (`PG0_HOME=<home>\hindsight\pg0`). It listens on
`127.0.0.1` on a port chosen at start, behind an API key generated for that run,
with MCP off and no model provider, so nothing a memory contains leaves the
machine. Text of library files is indexed into one knowledge bank per store,
tagged by scope. The index is derived: it can be rebuilt from the library at any
time, and a store that has had an index refuses to start the engine when the
database is missing, instead of letting it create an empty one.

### Setting it up

The runtime (Python environment, PostgreSQL binaries, models) is about 2 GB,
roughly ten times the installer, so the installer does not carry it. It is
downloaded once, on request:

- **Where to ask.** The installer's Memories page says it is optional and what
  it needs. The Memories page in the app offers it once ("Set up search").
  Settings > Memories > Search by meaning has **Set up**, and
  `ao memory engine setup` does the same from a terminal.
- **What it needs.** An internet connection (it downloads from the Python
  package index and, at first start, models from Hugging Face), about 2.5 GB of
  free disk, about 1.2 GB of memory while running, and **Python 3.11 or newer**
  already installed (python.org or the Microsoft Store). Setup tries each
  installed Python in turn, the long-released ones first, because the newest
  Python is often ahead of the packages the engine depends on.
- **Where it goes.** `MemoriesRuntime\<version>` beside the default Memories
  folder (`AO_MEMORIES_RUNTIME_DIR` overrides it). It holds no user data and can
  be deleted; setup rebuilds it. An uninstall leaves it, so a reinstall starts
  the engine without downloading again.
- **Progress and failures.** `ao memory engine status` and Settings show the
  state (`not_installed`, `installing`, `starting`, `running`, `stopped`,
  `error`) and the reason for an error; `logs\setup.log` in the runtime folder
  has the full output. Without the engine, or while it is down, search by words
  keeps working.

Once installed, the engine starts with the daemon whenever the store is ready.

Not implemented: scheduled `hindsight-admin` backups, learned memory banks
(which need a model provider and per-store consent), indexing of PDF, Office and
media files, the installer page on macOS and Linux (the app asks instead), and
translations of the Memories strings (other locales show them in English).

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
reinstall without being told where it is, is reported missing rather than
replaced when its folder is gone, and takes in the files an earlier version
kept. It never opens the desktop window, and compares every installed app's
registry keys, markers, executables and processes before and after each step.

It also takes search by meaning from nothing to working, the way a user would:
`ao memory engine setup` from the installed CLI downloads and installs the
pinned runtime into the lab, and the harness then checks that the engine runs
under the installed daemon, that PostgreSQL runs on the database inside the
chosen Memories folder and none appeared in the user profile, and that
questions sharing no words with the text find it, again after a restart, after
the upgrade and after uninstall and reinstall. That part needs an internet
connection, Python 3.11 or newer and several minutes; `--skip-engine` leaves it
out.
