# swarma-board

Swarma Board tracks a project's work, dependencies, and delivery across Git
worktrees. One board can cover a single repository or a product workspace with
several repositories. The CLI uses the same task and planning operations with
a local directory or a server reached over HTTP or a Unix socket.

## Quick start

Create a local board from the project root.

```sh
swarma-board init --project product
swarma-board add task 'Implement the API' --repo backend
swarma-board frontier
swarma-board plan --active
```

To share a remote board, start a server on a loopback address and create a
project through the CLI.

```sh
swarma-board-server --listen 127.0.0.1:8642
```

In another terminal, run the same board commands against the remote target.

```sh
export SWARMA_BOARD_STORE=http://127.0.0.1:8642
export SWARMA_BOARD_PROJECT=product
swarma-board init
swarma-board info
```

Set `SWARMA_BOARD_TOKEN` in the client environment if the server requires a
token. See [the CLI reference](references/cli.md) for flags and recovery and
[the workflow](references/workflow.md) for a multi-repo example.

## Haligward installation

Install the signed skill revision from this Git repository with Haligward.
From the checkout root, run the following after selecting the desired commit.

```sh
haligward skill check .
haligward profile install "$PWD" --as swarma-board --revision "$(git rev-parse HEAD)" --resolve --use
swarma-board version
```

The skill manifest exports both `swarma-board` and `swarma-board-server`.
The [skill](SKILL.md) describes the Lead's role and worktree workflow.

## Build and verify

Use Go 1.25.5 with the standard library. On the build host, run `make build`
to compile both commands to `bin/`, `make vet` for static checks, and
`make test` for the race-enabled suite. Use `make skill-check` to validate
Haligward packaging.

To mirror an external v2 spec bundle into `spec/`, run
`make spec-sync SPEC_SOURCE=/path/to/spec-bundle`. Set `SPEC_DEST` to choose
another destination.
