# CLI reference

Global flags may appear before or after the command. Use `--` before positional
text that begins with a dash. Quote multiword titles, notes, and descriptions.

## Select a board

| Setting | Resolution |
| --- | --- |
| Store | `--store`, then `SWARMA_BOARD_STORE`, then auto-discovery |
| Project | `--project`, then `SWARMA_BOARD_PROJECT`, then the discovered project |
| Token | `--token`, then `SWARMA_BOARD_TOKEN` |
| Note author | `--author`, then `SWARMA_BOARD_AUTHOR`, then `USER` |

A directory store uses local files. An `http://`, `https://`, or `unix://`
store connects to `swarma-board-server`. For auto-discovery, the CLI checks
parent directories for `.swarma-board.json` or an initialized `.swarma-board/`.
In a linked Git worktree it can also search from the common repository. A
config can specify `{"store":"unix:///tmp/board.sock","project":"product"}`.
Relative store paths in a config are relative to that config's directory.
Confirm the resolved target with `info`.

`init` uses the selected store or creates `.swarma-board/` in the current
directory. Use `--dir` to choose a local destination. For a remote store it
creates a project on the selected server. The default project ID is derived
from the current directory name.

## Commands

| Command | Common options |
| --- | --- |
| `init`, `info` | `init --project ID --dir PATH`, `info --json` |
| `add TYPE "Title"` | `--parent ID --desc TEXT --ac TEXT --priority high --repo NAME --label A,B --blocked-by ID1,ID2 --check TEXT`; repeat `--check` |
| `show ID` or `get ID` | Notes, checklist, resources, revision |
| `list` or `ls` | `--type TYPE --status STATUS --parent ID --repo NAME --assignee WORKER --label LABEL --blocked --search TEXT`; `--unblocked` for the opposite filter |
| `update ID` | `--title TEXT --desc TEXT --ac TEXT --status STATUS --priority PRIORITY --parent ID --repo NAME --assignee WORKER --branch BRANCH --commit SHA --add-label A,B --rm-label C`; use `--field=` to clear optional text fields |
| `status ID STATUS` | `--commit SHA --note TEXT` |
| `claim ID --by WORKER` | `--branch BRANCH --note TEXT` |
| `release ID` | `--by WORKER --status open\|blocked --note TEXT`; defaults to `open` |
| `link ID --blocked-by BLOCKER` | Add a dependency from `ID` to its prerequisite |
| `unlink ID --blocked-by BLOCKER` | Remove that dependency |
| `note ID "Text"` | `--author WORKER` |
| `check ID add "Text"` | `check ID done\|undo\|rm INDEX`; indices start at 1 |
| `rm ID` | Delete an element |
| `resource add ID FILE` | Basename becomes the resource name; override with `--name NAME`. Use `--name NAME --content TEXT` or `--name NAME --stdin` for other inputs. |
| `resource link ID URI_OR_PATH` | `--name NAME --desc TEXT`; otherwise derives a name from the target |
| `resource list ID` | List attachment metadata |
| `resource get ID NAME` | Write the provider's payload (file bytes or link URI) to stdout or `-o FILE` |
| `resource rm ID NAME` | Remove an attachment |
| `frontier` | `--all` includes assigned work; narrow with `--type TYPE --repo NAME` |
| `plan [SCOPE_ID]` | `--active`, `--phase N` (1-based), or `--critical-path` (omit phase rows) |
| `diagnose` | Print cycles, problems, and warnings |
| `export FILE_OR_DASH`, `import FILE_OR_DASH` | Transfer a JSON snapshot with attachment bytes; `-` means stdout or stdin |
| `version [--remote]` | Read client build info or the selected server's version |

Types are `epic`, `story`, `task`, and `bug`. Statuses are `open`,
`in_progress`, `review`, `blocked`, `done`, and `cancelled`. Priorities are
`low`, `medium`, `high`, and `critical`.

`--json` writes structured command results to stdout and an error object with
`code`, `message`, and optional `details` to stderr. Snapshot exports to stdout
are always JSON. Resource downloads to stdout emit the raw payload.

## Exit codes and recovery

| Exit | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Storage or transport failure, unusable plan, or unhealthy diagnosis |
| 2 | Invalid arguments, configuration, or input |
| 3 | Unauthorized or forbidden |
| 4 | Missing element/project or a state conflict |

- `revision_conflict` — Refresh the affected facts and revision with `show` or
  `info`. Re-evaluate the write and use `--if-match REV` if it still applies.
- `already_claimed` — Check the assignee with `show`. Coordinate a handoff or
  choose other work from `frontier`.
- `blocked` — Inspect `blocked_by` with `show` and use `plan --active` to
  see prerequisites. Resolve them before claiming or advancing the dependent.
- An unusable plan and an unhealthy diagnosis print their findings before
  exiting 1. Read stdout for the cycles or problems.
- `status --note` updates the status and then appends the note at the new
  revision. If the note step fails, read the element before deciding whether
  to append the note separately.
