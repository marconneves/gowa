# Working on the LTV Max fork

`marconneves/gowa` is a fork of [aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice).
It follows upstream closely and adds what LTV Max needs (WhatsApp Business labels, media types on `/statics`, our own image).

## Branches

| Branch           | What it is                                                                        | Who writes to it                     |
|------------------|-----------------------------------------------------------------------------------|--------------------------------------|
| `upstream-main`  | Exact mirror of upstream `main`                                                   | Only the `Upstream Sync` workflow (and, rarely, a manual fast-forward) |
| `main`           | Our product: upstream + fork features. Images are tagged from here               | Merged PRs, after review             |
| feature branches | One per task                                                                      | Anyone                               |

Remotes in a local clone: `origin` = `marconneves/gowa`, `upstream` = `aldinokemal/go-whatsapp-web-multidevice`.

## Keeping up with upstream

`.github/workflows/upstream-sync.yml` runs every 6 hours (and on demand from the Actions tab):

1. fast-forwards `upstream-main` to upstream `main` (it fails if they diverged: the mirror is never committed to);
2. opens or refreshes the PR **`upstream-main` → `main`** titled `Sync upstream <sha>`.

It never merges. Review the PR, run `cd src && go vet ./... && go test ./...`, and merge with **Create a merge commit**.

Known limits:

- `GITHUB_TOKEN` cannot push commits that change `.github/workflows/`. When upstream changes a workflow, the run fails at the
  mirror step; fast-forward by hand: `git fetch upstream main && git push origin upstream/main:upstream-main`.
- PRs opened by `GITHUB_TOKEN` do not trigger other workflows, so run the checks locally (or re-run them from Actions).

## Where a task starts

- **Could go upstream** (a fix or feature useful to every GOWA user): branch from `upstream-main`, open a PR to
  `aldinokemal/go-whatsapp-web-multidevice`, **and** merge the same branch into our `main` (PR to `main`). We do not wait for
  upstream to ship it.
- **Only ours** (LTV Max specifics, fork CI, docs site): branch from `main`, PR to `main`.
- **Upstream declines a PR**: nothing to undo. The feature stays in our `main`; the sync keeps bringing upstream's changes.
  When upstream later merges its own version of the same thing, resolve the conflict in the sync PR in favor of upstream
  unless ours is needed.

## Migrations

Chat-storage migrations are positional (`getMigrations()` in `src/infrastructure/chatstorage/sqlite_repository.go`): a
database records how many have run. Ours are appended after upstream's.

- In a sync PR where upstream appended migrations, keep upstream's first and move ours after them, and add a guard so
  databases that already ran ours do not run them twice (`CREATE ... IF NOT EXISTS`, column checks).
- Once a database has been migrated by a fork image, **do not run an upstream image newer than v9.7.0 against it**:
  its new migrations would be skipped. Rolling back to upstream v9.7.0 is safe.

## Releases and images

- Tag `main` as `<upstream version>-cg.<n>` (for example `v9.11.0-cg.1`). The `Fork Image` workflow publishes
  `ghcr.io/marconneves/gowa:<tag>` and `:latest` for amd64 and arm64.
- `AppVersion` in `src/config/settings.go` stays the upstream version: it is part of the linked-device name customers see.
- The upstream release workflows are guarded to run only in the upstream repository.

## Live calls

Live voice/video calls (`WHATSAPP_CALL_AUDIO`, default **off**, also off in the image) live in
`src/infrastructure/livecall/` and depend on `github.com/purpshell/meowcaller`, pinned at the last commit built on
upstream whatsmeow. meowcaller reaches into whatsmeow's unexported `nodeHandlers`: **after every whatsmeow bump (sync PRs
included) re-test a real call**. Guide: [docs/calls.md](docs/calls.md).

## Dashboard (local test only)

The image and the code keep `APP_UI_REPO=aldinokemal/gowa-ui` as the default. The call UI lives in an internal,
unlicensed fork of the dashboard (`marconneves/gowa-ui`): it is **only for local testing**, never the default, never in
the image or any workflow. `scripts/poc-lan.sh` serves a local build of it through `APP_UI_CACHE_DIR` with
`APP_UI_AUTO_UPDATE=false`.

## Docs

The docs site (`docs/site/`, published to GitHub Pages by `docs-pages.yml`) renders `docs/openapi.yaml` and the guides in
`docs/`. Change the contract in `docs/openapi.yaml`; do not copy it elsewhere.
