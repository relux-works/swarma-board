# Frontend and backend in one product workspace

Start with a product directory containing two Git repositories.

```text
product/
  .swarma-board/
  backend/
  frontend/
```

## Lead sets up the board

For a local board, run this from the product root.

```sh
swarma-board init --project product
swarma-board info
```

For a remote board, provision the same project on a running server. This
example uses a Unix socket. Supply `SWARMA_BOARD_TOKEN` if the server requires
one. Every shell in the walkthrough uses the same store and project values.

```sh
export SWARMA_BOARD_STORE=unix:///tmp/board.sock
export SWARMA_BOARD_PROJECT=product
swarma-board init
swarma-board info
```

From the product root, put the API contract in `backend/docs/api-contract.md`
and seed a fresh board. The example IDs assume these are the first three tasks.

```sh
swarma-board add task 'Implement the product API' --repo backend --priority high
swarma-board add task 'Build the product UI against a fixture' --repo frontend
swarma-board add task 'Connect the UI to the product API' --repo frontend \
  --blocked-by TASK-001,TASK-002
swarma-board resource add TASK-001 backend/docs/api-contract.md
swarma-board resource link TASK-003 backend/docs/api-contract.md --name api-contract
swarma-board frontier
swarma-board plan --active
```

The Lead keeps the attached contract available to both workers. The frontend
worker can read it with `swarma-board resource get TASK-001 api-contract.md`.
The `blocked_by` edges place integration after both the backend API and the
frontend fixture work. The Lead may bring up both workers via their runtime
or Sanctuary.

## Two workers claim and deliver concurrently

Create isolated worktrees from the product root. In local mode these worktrees
can discover the board through their original repositories. In remote mode
each shell inherits or sets the remote store and project.

```sh
product_dir=$PWD
git -C backend worktree add -b feat/product-api "$product_dir/../backend-api"
git -C frontend worktree add -b feat/product-ui "$product_dir/../frontend-ui"
```

In the backend worktree, the backend worker claims the API task.

```sh
cd "$product_dir/../backend-api"
swarma-board claim TASK-001 --by backend-worker --branch feat/product-api
```

In parallel, the frontend worker claims the fixture-based UI task from its
own worktree.

```sh
cd "$product_dir/../frontend-ui"
swarma-board claim TASK-002 --by frontend-worker --branch feat/product-ui
```

Each worker implements the task, runs their repository's tests, and commits
the reviewed change with `git commit -S`. When ready for review, run
`swarma-board status TASK-001 review --commit "$(git rev-parse HEAD)"` in the
backend worktree and the corresponding command for `TASK-002` in the frontend
worktree.

The Lead reviews and merges each branch in its own repository. For a clean
fast-forward merge, run the following from the product root.

```sh
git -C backend merge --ff-only feat/product-api
swarma-board status TASK-001 done --commit "$(git -C backend rev-parse HEAD)"
git -C frontend merge --ff-only feat/product-ui
swarma-board status TASK-002 done --commit "$(git -C frontend rev-parse HEAD)"
swarma-board frontier --repo frontend
```

`TASK-003` is now ready for a separate frontend worktree and claim. Follow the
same signed commit, test, review, and merge workflow for that task.
