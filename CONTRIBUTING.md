# Contributing to Farranest

Bug reports, fixes, translations, docs and features are welcome. For anything bigger than a small fix, open an issue or a discussion first, so we can agree on the approach before you spend time on it.

The full guide is on the docs site: <https://farravid.github.io/farranest/contributing/>. The short version:

## Set up and test

You need Go 1.27 and Node 24.

```sh
npm ci && npm run build   # web UI into dist/, which Go embeds
npm test && npm run lint:css
go vet ./...
go test ./...
FARRANEST_DEMO=1 FARRANEST_COOKIE_SECURE=false FARRANEST_DATA_DIR=./data go run ./cmd/farranest
```

Demo mode fills every screen with simulated data. Sign in at `http://127.0.0.1:8080` with `admin` / `farranest-demo`.

## Rules

- **Conventional Commits** for commit messages and PR titles (`feat(updates): ...`, `fix: ...`, `docs: ...`). Releases and the changelog come from them.
- **Tests.** New behavior has tests; a bug fix has a test that fails without the fix. A test that needs the network or Docker skips itself with `testing.Short()` or a build tag, because the image build runs `go test ./...` offline.
- **Two languages.** Each UI string exists in `src/i18n/en.ts` and `src/i18n/es.ts`.
- **No personal data.** Use `example.com`, `home.arpa`, documentation IP ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`) and made-up names. No real hostnames, tokens, emails or screenshots of your own homelab.
- **Migrations** are numbered in order in `internal/store/migrations`. Check `dev` for the next free number. A migration that is already merged never changes; fix it with a new one.
- **Docs.** If behavior, configuration or the API changes, update the page under `website/` in the same pull request.

## Pull requests

Branch from `dev` and open the pull request against `dev`, which is the default branch. Keep the change focused, fill in the pull request template and make sure CI passes. A maintainer squash-merges after review, so the pull request title becomes the commit message and the changelog entry. Pull requests written with AI help get the same review as any other.

`main` receives only releases: when a version is ready, `dev` is merged into `main` and release-please publishes it ([RELEASING.md](RELEASING.md)).

## Try the development version

`dev` holds everything merged since the last release. To run it locally:

```sh
git switch dev && git pull
npm ci && npm run build
FARRANEST_DEMO=1 FARRANEST_COOKIE_SECURE=false FARRANEST_DATA_DIR=./data go run ./cmd/farranest
```

Every push to `dev` also publishes the images `ghcr.io/farravid/farranest:edge` and `:sha-<short>`. Released versions are `:X.Y.Z` and `:latest`.

By taking part you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md). Report security problems as described in [SECURITY.md](SECURITY.md).
