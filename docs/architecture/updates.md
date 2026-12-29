# Container updates

Code: `internal/updates`, `internal/upd`, `internal/ai`, `internal/versions`, `internal/registry`, `internal/releasenotes`, `internal/gitops`, `internal/inplace`.

Shared types and interfaces are in `internal/upd`; the orchestrator
(`internal/updates`) sees only those.

## Where an update is applied

| The container… | How | How it is reverted |
|---|---|---|
| has its compose file in a git repository and the **tag** changes | **GitOps** (`internal/gitops`): only the `image:` line changes, as a **commit** to the branch, a **PR**, or a PR Farranest merges itself (`pr_automerge`). The push deploys; git never drifts from what runs. | a new commit that undoes it (or a PR back) |
| is a third-party app whose compose file is only on its machine, inside the agent's `compose.roots` | **host compose** (`internal/hostcompose`): the agent edits the `image:` line and runs `docker compose pull` and `up -d --no-deps` for that service | see [host-compose.md](host-compose.md) |
| has no repo or editable compose, or only the **digest** changes | **in place** (`internal/inplace`): pull and recreate with the same configuration through `socket-proxy-updater`, which is off until a person enables it | recreate with the previous image, kept until verification ends |

The repository comes from the Compose labels (`working_dir`, `config_files`,
`service`) and the `hostPath → repo/repoPath` mapping in
`settings.updates.git.repos`. The line is edited as text, never by
re-serializing YAML, so comments, order and anchors stay. If the line uses
`${VARIABLE}` or is not found, nothing is touched and a version change is never
done in place instead (the file would still say the old version and the next
`docker compose up` would go back); the item says "update it by hand". If the
forge or the agent does not answer, the location is unknown and the update is
not scheduled in that pass.

## Mandatory stops and database majors

`versions/stops.go` holds the declarative list of images with mandatory stops
and the page of their documentation that says so; `Strategy.OneMajor` is the
same rule asked by a person. `versions.NextStop` gives the first stop between
two versions. The check offers it instead of the newest version (`Item.Stop`),
and `Manager.Apply`, which every path goes through, refuses a tag that skips
it (`skips_stop`).

`versions/database.go` reads the engine and its major from the tag, or from
the image config when the tag does not tell. `Manager.dbMajor` compares both
images, also when only the digest changes. A different or unknown major makes
the change a `major` with a `Database` in the item: never scheduled, an
approval for anyone but a person, and applied only in host compose, the one
mode with a data copy (`no_copy` otherwise). The run fails before touching
anything if the copy does, or if the agent reports a mount left out of it
(`Snapshot.LeftOut`; nil, from an older agent, counts as unknown and stops it
too). `Apply` resolves the tag again and does not trust the last check: if a
person has not been shown that warning, the first `Apply` returns
`database_major` with the text to read. An approval stores the warning it
showed (`seen`, written by the server, never taken from the key), so a check
in between does not undo it. `Revert`, and `Apply` to an older major, refuse
any change of major with `database_major` for everyone: the data are already
converted, and MariaDB, for one, starts on them without an error.

## Forges

The git host sits behind `gitops.Forge`. Two implementations:

- **Gitea-compatible** (`NewGitea`, provider `gitea`): the `/api/v1` shared by
  Gitea and its forks (Forgejo, Codeberg).
- **GitHub** (`NewGitHub`, provider `github`): github.com
  (`https://api.github.com`, the default when no URL is set) and GitHub
  Enterprise Server (`https://<host>/api/v3`), with a personal access token
  (classic or fine-grained). GitHub Apps are not supported.

Configured in `settings.updates.git = {provider, url, token, repos}`. `Commit`
writes all files in one commit and refuses if any file changed since it was
read (`ErrConflict`). `Merge` returns `ErrNotMergeable` when the forge refuses
(protected branch, conflict, failing checks); the PR then stays parked
(`pr_open`), does not block the queue, is polled every ~30 s, and if a person
merges it Farranest deploys, verifies and reverts like any other run. In `pr`
mode the revert is also a PR, so a failed run ends in `revert_failed` with the
PR link until someone merges it. After a commit or merge Farranest waits up to
`deployTimeoutSeconds` (15 min) for the container to run the new image; if it
never deploys, the commit is reverted so git keeps telling the truth.

The person's git host is a destination they configured: airgap mode does not
cut it. `releasenotes` reads notes from GitHub and from the configured
Gitea-compatible host.

## In place

**Interrupted swap in place** (`inplace.Recover`, `resumeInPlace`). `swap`
renames containers to `<app>-farranest-<new|old|failed>-<time>`, and the hub
can die between any two steps. The next start looks for the marks of that run
(none older than it: a leftover copy of another update never counts) and either
goes on verifying the new container, if it is up, or puts the old one back. The
container called `<app>` has no mark, so Docker's times tell whether it is the
one `swap` created (made while the old one ran) or stopped (down after the new
one was made). If they do not fit, nothing is touched and the run ends as
`revert_failed`. `main` waits up to 8 s
for running updates, and then stores the notices still queued.

While it is kept stopped, the old container has the restart policy `no`
(`POST /containers/{id}/update`, which `socket-proxy-updater` already allows
with `CONTAINERS` and `POST`): with `always`, a Docker restart would start it next to the
new one, both on the same data. The new container has the app's policy. Going
back (`putBack`), the one that failed gives it up before the old one gets it,
and carries it in its name in between
(`<app>-farranest-failed-<time>-<policy>.<retries>`), so a cut does not lose it.
A run that dies while going back resumes the same way: it ends as `reverted`
once the app runs the previous image, and until then it goes back again.

**Special containers.** Containers that lend their network to others
(`network_mode: service:…`) never update alone. Farranest's own containers
(`farranest.self: "true"`) are `pinned` and never recreated in place, not even
on request (409 `self`): the updater proxy would receive its own stop order.

## Strategies

| Strategy | Looks for | Example |
|---|---|---|
| `digest` | same tag, new digest | `latest`, `stable`, `16` |
| `semver` | highest tag meeting a constraint: `^1.2`, `~1.2.3`, `>=1.2 <2` | `v2.2.3` with `^2` |
| `pattern` | highest tag matching a regex | `^\d+\.\d+-alpine$` |
| `pinned` | nothing (`@sha256:` in the compose, or a tag marked fixed) | `redis:7@sha256:…` |

- **Inference**: `@sha256` → `pinned`; floating tag → `digest`; semver tag →
  `semver` with `^`, or `~` for databases and search/vector engines; anything
  else → `pinned` with the reason. Labels `farranest.update.strategy`,
  `.constraint`, `.pattern`, `.auto`, `.min-age` override inference; what a
  person sets in the web overrides labels.
- **`pattern` order**: by number, never by text. A tag that is not a version
  (`cpu-1.10.1`, `8u392-b08-jre`, `main-20240922-<hash>`) is compared number by
  number, and only with tags whose text is the same; a commit hash is ignored.
  A dotted number never goes down, and a number before the first dotted one
  (`cu121-1.10.1`) names the build and has to match. A tag with no number, or
  with only a hash, has no order: it is never offered another.
- **What WUD labels mean**: `wud.tag.include` becomes a `pattern` (keeping the
  tag's shape, not its upper bound, except for databases),
  `wud.trigger.include` decides auto-apply, `wud.watch=false` is `pinned`.
  `farranest.update.*` labels win over WUD's.
- **`auto`**: how much is applied without asking. Default `patch` (digest
  included), or `FARRANEST_UPDATES_AUTO` (`none`, `digest`, `patch`, `minor`,
  `major`) for containers without labels. Databases never go above patch alone.
- **Majors** go alone only when the AI read the notes (including those of the
  first release of every major the jump crosses) and the updates agent's
  "before" review says proceed. Without AI a major waits. A waiting major does
  not block the best version of the current major, offered meanwhile; the
  major shows in `beyond` with `held`.
- **`beyond`** is the newest version of the same family the strategy does not
  offer, for every strategy that reads the registry, `digest` included when
  the tag is a version (`v3` shows `v4.0.0`). What a one- or two-number tag
  already moves to is not past it (`v3` runs `v3.4.3`). Shown, never applied
  alone. In `digest` the tag list is optional: if the registry refuses it,
  the digest is still checked and the last `beyond` stays. One `update.beyond` notice (info) per check lists the
  containers whose `beyond` (without `held`) was not announced yet; kv
  `updates.beyond.notified` keeps the last tag announced per container, so
  each version is announced once, across restarts and inventory gaps. A tag
  that `versions.Classify` rates `patch` over the last one announced is
  skipped and leaves the kept tag as it was.
- **Minimum age**: a version does not apply alone until it is `minAgeDays` old
  (default 3) from the image's `created`; until then `waiting_age`.
- An API key with `update` cannot do more than Farranest alone: a major not
  judged safe, a `pinned` image or a database above patch get 202 and an
  approval.

## Pipeline

1. **Check** registries (`internal/registry`: Docker Hub, GHCR, lscr.io, Quay,
   Codeberg, any OCI v2; ETag cache; a 429 is `rate_limited` with a retry time,
   never an alert). Off until a person enables it; airgap cuts it.
2. **Release notes** from the image's `org.opencontainers.image.source`.
   If reading them fails, the risk is not saved and the next check tries again.
3. **Risk**: a heuristic (breaking, migration, deprecation, new env vars,
   major jump) plus, with AI, the same classification in JSON. Notes are
   untrusted; the AI can only raise the heuristic's risk.
4. **Before review** by the updates agent for automatic tag changes:
   `proceed` or `wait` (with an explanation; a person can
   still apply). It is told which release notes could not be read or were cut;
   the versions of a jump share the space for them.
5. **Apply** inside a maintenance window, in the configured windows (local
   time, checked every 5 min). Up to 3 updates at once, from different compose
   projects; within a project one at a time; a network provider alone.
6. **Verify** for `verifySeconds` (default 10 min). A container that stops,
   disappears or is `unhealthy` fails at once. Its monitor is checked at the
   start, whatever its interval (`Engine.CheckNow` confirms a failure at the pace
   of the retries), and counts only at the
   end, after one more check, because an app may take minutes to start: the
   maintenance window stays open until then, and `Engine.RealStatus` reads the
   status under it. The window lasts through the way back, and once the previous
   version is up it is replaced by one of `verifySeconds`, for that version to
   start: a monitor still down when it ends alerts then. The window has an end of its own, so a run that a restart
   cuts never leaves the monitor silent; a resumed run opens another one. New
   log errors fail it at the end too (rate over `max(3/min, 2×` the previous
   rate`)`). Then the **after** review; `broken` fails the run.
7. **On failure**: revert (or keep, see [host-compose.md](host-compose.md)), alert, webhook
   `update.failed`. A failure caused by something external and passing
   (registry rate limit, network, timeout, forge 5xx, agent offline, or a
   restart of Farranest before anything changed) with the
   new version never running is `transient` and retried up to 3 times.
8. **24 h review**: a day later the updates agent looks again; it only
   notifies.

Only the image that was assessed and aged is applied: in place pulls by
digest; host compose checks the tag still points to the assessed digest, and
if it moved the run ends without change or notice (`superseded`). "Revert to
this version" is a new update toward the old version by the same path.

**AI fix proposals.** After a failed update the updates agent (mode
`fix`) gets the compose and `.env` files with secret values masked, the
diagnosis and the notes, and answers strict JSON (`edits` of exact,
unique `find` strings and new `env` keys; a `.env` can only get new keys). The
fix is **never applied alone**: it waits for a person, and for an API key the
apply is an approval with the diff. If the fix also fails, it is reverted and
left to a person; fixes are never chained. A fix that changes the version again
(the failed update had gone back) follows the rule in [host-compose.md](host-compose.md): without a snapshot of
its own it stays on the new version.
