# ao memory

Keep files as memories. A memory lives in the user's Memories folder, outside
the app: it outlives the session that made it, keeps a version history, and is
found by search from any later session. Installing, updating or removing the
app never deletes it.

## Syntax

```text
ao memory add <path>... [--title <title>] [--note <why it matters>] [--into <memory-id>]
ao memory search <words>...
ao memory ls [--session <id>] [--trash]
ao memory show <memory-id>
ao memory export <file.zip> [memory-id...]
ao memory rm <memory-id>
ao memory restore <memory-id>
ao memory store status
```

## Keeping something

```bash
ao memory add report.html --title "Q3 revenue report" --note "Final numbers the board approved"
ao memory add site/ notes.md --title "Landing page"
```

- The files are **copied**. The originals stay where they are.
- A folder keeps its own name as the first path element, so a page's relative
  links to its images keep working.
- To update a memory later, add the file again with `--into <memory-id>`. That
  records a new version; earlier versions are kept.
- A deliverable you register with `ao artifact add` is kept as a memory by
  itself. Use `ao memory add` for anything else worth finding again: a decision
  record, a dataset, reference material the user gave you.

Write a title a person would search for, and a note that says what it is and
why it matters. Do not keep working material (drafts, logs, build output).

## Finding something

```bash
ao memory search onboarding checklist
```

Search always matches words in titles, notes, file names and text content. When
the user has set up search by meaning, it also finds related content that shares
no words with the query, and says so. Search before redoing work an earlier
session may already have done.

## When memories are unavailable

`ao memory` commands fail with `MEMORIES_UNAVAILABLE` and the reason when the
user has not chosen a Memories folder, or when the folder cannot be reached (an
unplugged drive, a moved folder). Do not try to work around it by writing
somewhere else: tell the user what the message says. `ao memory store status`
shows the folder and its state. Choosing, moving or creating the folder is the
user's decision.

`ao memory rm` only moves a memory to the trash in that folder. Emptying the
trash is the user's action.
