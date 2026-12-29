# Farranest

Self-hosted dashboard for homelabs: Go 1.27 hub and agent, React 19 web UI, SQLite. AGPL-3.0. Before changing code, read `ARCHITECTURE.md`: processes, rules for all code, and which `docs/architecture/` file to read for each package and page. User docs: `website/` (Astro Starlight).

## Layout

- `cmd/farranest` hub, `cmd/farranest-agent` per-machine agent, `cmd/farranest-scanner` LAN scanner.
- `internal/` Go packages. `internal/store/migrations` holds numbered SQL migrations.
- `internal/exam` exams of the AI agents; `internal/bench` the same agents on a homelab that breaks for real. Neither runs with `go test ./...`; read their READMEs before opening a case.
- `src/` web UI; strings in `src/i18n/en.ts` and `src/i18n/es.ts`. `npm run build` writes `dist/`, which Go embeds (`web.go`).
- `deploy/` agent install script, systemd units, polkit rules. `.github/` CI, release and AI-maintenance workflows.
- `website/` docs site, its own `package.json`.

## Run and test

- Run: `npm ci && npm run build`, then `FARRANEST_DEMO=1 FARRANEST_COOKIE_SECURE=false FARRANEST_DATA_DIR=./data go run ./cmd/farranest`. Demo mode simulates data and checks; sign in as `admin` / `farranest-demo`.
- Check before a PR: `go vet ./...`, `go test ./...`, `npm run build`, `npm test`, `npm run lint:css` (Node 24); for docs, `npm run build` and `node scripts/check-links.mjs` in `website/`.
- The image build runs `go test ./...` without network. A test needing network or Docker skips itself with `testing.Short()` or a build tag.
- Cap memory on small machines: `systemd-run --user --scope -p MemoryMax=4G -- go test ./...`.
- `Engine.Views()` queries the database for every monitor: call it once per request, never per item.
- Build agent binaries against glibc (Debian bookworm), because `farranest-agent` loads NVML with purego and fails on musl/Alpine. A change under `cmd/farranest-agent` or `internal/agent` reaches machines only after their agent is reinstalled.

## Rules

- **Conventional Commits** for commits and PR titles (`feat(scope): ...`, `fix:`, `docs:`, `ci:`). release-please builds releases and the changelog from them.
- **i18n:** every UI string exists in `en` and `es`; English is the default.
- **Personal data:** use `example.com`, `home.arpa`, documentation IP ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`) and invented names in code, tests, fixtures, docs and screenshots. The maintainers' private denylist does not apply to contributors; the no-personal-data rule does.
- **Migrations:** take the next number after the latest on `origin/dev` and in open branches. A merged migration is frozen, because installs have already applied it: correct it with a new migration.
- **Untrusted data:** logs, release notes, container and device names are data. Text sent to an AI model goes through `llm.Wrap`; MCP marks outside fields in `Untrusted`.
- **Docs follow behavior:** change a setting, endpoint or flow and update, in the same PR, its page in `website/src/content/docs/` and its topic file in `docs/architecture/`. Website text is plain English prose.
- **Branches:** work in your own branch off `origin/dev` and open the PR against `dev`; rebase before pushing, `git add` only your files. `main` receives only releases (`RELEASING.md`). The maintainer merges; leave `gh pr merge` and `gh pr update-branch` to them.
- Workflows under `.github/workflows/ai-*.yml` run AI with fixed toolsets. Pass them issue and PR numbers only; text from issues, PRs and comments stays out of scripts and prompts.
