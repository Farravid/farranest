# Releasing

`dev` collects every merged pull request (squash merges, Conventional Commits titles). `main` receives only releases. A release goes from "this is X" to a published, checked version in five steps.

The commands use `X` for the version without the leading `v`, for example `0.2.0`.

## 1. Check that dev is ready

```sh
git fetch origin
gh run list --branch dev --limit 5        # CI, E2E install and Images green on the last push
git log --oneline origin/main..origin/dev # what this release contains
```

Every commit in that list needs a Conventional Commits title: release-please skips any other title, and the change then appears nowhere in the changelog.

## 2. Merge dev into main with a merge commit

```sh
gh pr create --base main --head dev --title "chore: release X" --body "Release-As: X"
# wait for the required checks on that pull request
gh pr merge <number> --merge --subject "chore: release X" --body "Release-As: X"
```

- **Merge commit, never squash.** release-please reads each commit of `dev` through the merge; a squash would turn the release into one `chore:` line. The `main` ruleset allows only merge commits.
- **`--subject` is required.** GitHub's default title, `Merge pull request #N from ...`, is not a Conventional Commit; release-please cannot parse it and ignores its `Release-As` footer, so the version falls back to the computed one.
- `Release-As` makes the version exactly X. It also adds one line, `release X`, under *Miscellaneous Chores* in the changelog: release-please always lists the commit that sets the version.

## 3. Merge the release pull request

The push to `main` runs `release.yml`, and release-please opens or updates the pull request `chore(main): release X`. Check it:

- the title says X;
- `CHANGELOG.md` groups the commits since the last tag under *Features*, *Bug Fixes* and the other sections, each with its pull request number.

Then merge it with a merge commit:

```sh
gh pr merge <number> --merge
```

A pull request that release-please opens with `GITHUB_TOKEN` may start no workflows, so its required checks can stay pending. Its content is the commit already checked in step 2 plus the version files; in that case add `--admin`.

## 4. Check what was published

The merge runs `release.yml` again, which tags `vX`, creates the GitHub release, attaches the agent binaries and publishes the images.

```sh
gh run watch $(gh run list --workflow release.yml --branch main --limit 1 --json databaseId --jq '.[0].databaseId')
gh release view vX                                    # notes grouped like CHANGELOG.md; binaries, checksums.txt and signatures attached
docker buildx imagetools inspect ghcr.io/farravid/farranest:X
docker buildx imagetools inspect ghcr.io/farravid/farranest:latest   # same digest as :X
```

The docs site deploys from `main` (`docs.yml`) when the merge changed `website/`; check that run too with `gh run list --workflow docs.yml --branch main --limit 1`.

## 5. Bring the release back into dev

`main` now has the release commit (`CHANGELOG.md`, `.release-please-manifest.json`) that `dev` lacks. Merge it back so `dev` contains the tag:

```sh
git switch dev && git pull
git merge --no-edit origin/main
git push origin dev
```

The `dev` ruleset accepts only squash pull requests; this push goes through the admin bypass. Never squash this merge: the tag must stay an ancestor of `dev`.
