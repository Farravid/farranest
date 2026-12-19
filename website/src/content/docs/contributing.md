---
title: Contributing
description: Set up a development environment, run the tests and send a pull request.
---

Bug reports, fixes, translations, docs and features are all welcome. For anything bigger than a small fix, open an issue or a discussion first so we can agree on the approach before you spend time on it.

## Set up

You need Go 1.27 and Node 24.

```sh
git clone https://github.com/Farravid/farranest.git
cd farranest
npm ci && npm run build        # web UI into dist/ (Go embeds it)
CGO_ENABLED=0 go build -o farranest ./cmd/farranest
FARRANEST_DEMO=1 FARRANEST_COOKIE_SECURE=false FARRANEST_DATA_DIR=./data ./farranest
```

Demo mode fills every screen with simulated data and touches nothing on your network. Sign in at `http://127.0.0.1:8080` with `admin` and `farranest-demo`. After changing the web UI, run `npm run build` again and restart the binary, which embeds `dist/`.

## Test

```sh
go vet ./...
go test ./...
npm run build
npm test
npm run lint:css
```

`go test ./...` also runs while the Docker image builds, without network access. A test that needs the network or Docker must skip itself with `testing.Short()` or a build tag.

Give builds and tests a memory ceiling if your machine is small, for example `systemd-run --user --scope -p MemoryMax=4G -- go test ./...`.

## Rules for changes

- **Conventional Commits.** Commit messages and PR titles look like `feat(updates): ...`, `fix: ...`, `docs: ...`. Releases and the changelog are generated from them.
- **Tests.** New behavior has tests. A bug fix has a test that fails without the fix.
- **Two languages.** Every string in the UI exists in `src/i18n/en.ts` and `src/i18n/es.ts`. English is the default. A new string in one file and not the other fails review.
- **No personal data.** Use `example.com` and `home.arpa` for domains, documentation ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`) for addresses and made-up names for people and machines. No real hostnames, tokens, emails or photos of your homelab in code, tests, fixtures, docs or screenshots.
- **Migrations** are numbered in order in `internal/store/migrations`. Another branch may have taken the next number: check `dev` before choosing one. A migration that is already merged never changes, because existing installs have applied it; fix it with a new migration.
- **Data from outside is data.** Logs, release notes and container names must never be treated as instructions. What goes to an AI model is wrapped with `llm.Wrap`, and in MCP the outside fields are marked `Untrusted`.
- **Binaries.** `farranest-agent` is built against glibc, not musl: it loads NVML at run time and does not start on Alpine.
- **Docs.** If a change alters behavior, configuration or the API, update the page under `website/` in the same pull request.

## Pull requests

Branch from `dev`, the default branch, and open the pull request against it. Keep the change focused and fill in the pull request template: what and why, the risk, and how you tested it. CI runs the Go tests, the web tests and build, `govulncheck`, `actionlint`, `shellcheck`, the migration checks and an end-to-end install. A maintainer squash-merges after review, so the pull request title becomes the commit and the changelog entry. Pull requests that were written with AI help are welcome, with the same rules and the same review.

## Branches and releases

- `dev` holds everything merged since the last release. Every push to it publishes the images `:edge` and `:sha-<short>`. To try it, run `git switch dev && git pull` and start the demo as shown above.
- `main` holds released versions only. When a version is ready, a maintainer merges `dev` into `main`; release-please then opens a release pull request with the changelog, and merging that pull request tags `vX.Y.Z`, publishes the GitHub release, the images `:X.Y.Z` and `:latest`, and this site. The steps are in [`RELEASING.md`](https://github.com/Farravid/farranest/blob/dev/RELEASING.md).

## Work on the docs

The site you are reading is Astro Starlight, in `website/`:

```sh
cd website
npm ci
npm run dev
```

## Conduct and security

Everyone taking part follows the [Code of Conduct](https://github.com/Farravid/farranest/blob/main/CODE_OF_CONDUCT.md). Report vulnerabilities privately, as described in [Security](../security/#report-a-vulnerability).
