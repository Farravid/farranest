<h1><picture>
  <source media="(prefers-color-scheme: dark)" srcset="./lib/assets/wordmark.dark.png?raw=true">
  <source media="(prefers-color-scheme: light)" srcset="./lib/assets/wordmark.light.png?raw=true">
  <img alt="Mastodon" src="./lib/assets/wordmark.light.png?raw=true" height="34">
</picture></h1>

This version introduces very few user-facing changes but substantially reworks Mastodon's internals to increase security, support new protocols, and pave the way for new features. Updating to this version will be required for zero-downtime migration to the upcoming Mastodon 5.0.

## Upgrade overview

This release contains upgrade notes that deviate from the norm:

ℹ️ Requires assets recompilation\
ℹ️ Requires streaming server restart\
ℹ️ Requires unusually long database migrations

For more information, view the complete release notes and scroll down to the upgrade instructions section.

## Changelog

### Added

- Add audit logs for Hashtags (#39473, #39337 and #39670)
- Add search field to admin ip blocks (#39404)
- Add notifications for out-of-support versions of Mastodon (#39732 and #39734)
- Add Elasticsearch request timeout of 10s (can be overridden through `ES_QUERY_TIMEOUT`) (#40064)
- Add ActivityPub attributes to current span when processing Activities (#40041)
- Add OTel span attribute to deprecated endpoints (#40030)
- Add default permission check to admin area (#39974)
- Add uniqueness constraint on Account `uri` (#39882, #39999 and #39861)
- Add new theme tokens `bg-blend`, `bg-highlight`, and `border-strong` (#39786)
- Add support for `Link` objects in `attachment` (FEP-8967) (#36104, #39977 and #39983)
  - Mastodon will use the first `Link` attachment, if any, as preview card.
  - If there is no `Link` attachment, Mastodon will still scan the message content's to populate one. This may change in a later release.
  - Mastodon sets a `Link` attachment for outgoing posts with a preview card.
- Add support for remote accounts changing handles (#39785, #39850, #39865 and #40045)
  - ActivityPub actor `id` is now used as the primary identifier, instead of webfinger handle.
  - Remote actors that change handles are now renamed instead of a duplicate account being created then the two merged.
  - Mastodon does not offer its users to change handles yet.
  - The concept of “invalid handles” has been added to handle some edge cases. An account with an invalid handle
    is an account for which the handle cannot be currently verified, but is otherwise valid.
    In the REST API, they have their `username` and `domain` attribute overridden and this is made explicit through the [`invalid_handle` attribute](https://docs.joinmastodon.org/entities/Account/#invalid_handle).
- Add outgoing RFC9421 HTTP Message Signatures as fallback to earlier draft (#39756)
- Change how local users' keypairs are stored (#39658, #39668, #39662, #39684, #39686, #39690 and #40138)
  - This moves local users' keypairs to the dedicated table that was created in 4.6.
  - Private keys are now encrypted at rest, and the new infrastructure will allow for key rotation in the future.
- Add support for `expires` in Linked Data Signatures and Object Integrity Proofs (#39701)
- Add verification of FEP-8b32 Object Integrity Proofs (#39530, #39728, #39754, #39760, #39522 and #39747)
  - Both `eddsa-jcs-2022` and `mldsa44-jcs-2024` are supported.
  - `mldsa44-jcs-2024` verification requires OpenSSL >= 3.5 to be verified.
- Add support for Ed25519 signatures in HTTP Message Signatures (#39518)
- Add inbound support for FEP-521a (#39497, #39618, and #39725)

### Fixed

- Fix autosuggestions overstaying their welcome in languages that don't use spaces (#40217)
- Fix error when processing remote actors with `null` public keys (#40194)
- Fix various off-by-one errors in statistics time ranges (#40193)
- Fix `/deck` being removed from path when resizing window (#40180)
- Fix error in `tootctl media refresh` when cleaning some incompletely processed files (#40056)
- Fix plain-text formatter not treating `<BR>` as newline (#40079)
- Fix performance of listing follow requests by adding appropriate index (#40033)
- Fix missing `on_delete: :cascade` on `GeneratedAnnualReport` foreign key (#40063)
- Fix `DeleteAccountService#purge_favourites!` only invalidating deprecated cache keys (#40048)
- Fix spam-filtered scheduled posts raising an error rather than being silently ignored (#40051)
- Fix error when processing backups for deleted accounts (#40053)
- Fix notification filter selection after settings change (#39872)
- Fix timeline unable to load more when the last item is a `inline-follow-suggestions` (#39773)
- Fix embedded videos restarting when interacting with post (or other posts in the same feed) (#39746)
- Fix N+1 queries when rendering accounts on the admin collection page (#39738)
- Fix authored posts not immediately appearing in timelines (#39733)
- Fix newletter button display on some e-mail clients (#39634)
- Fix handling of `rdf:langString` in media `summary` and `name` (#39590)
- Fix error when rejecting appeal of already-deleted user (#39490)
- Fix navigation switching to user “Account” category when viewing appeal for moderation interface (#39476, #39619 and #40026)

### Changed

- Change follow recommendation materialized views to manually-maintained tables (#40039)
- Change database schema to distinguish deleted-but-not-suspended accounts (#23617, #40027, #40029, #40034, #40083 and #40078)
- Change reblogs to be deduplicated within the last 80 posts instead of the last 40 (#39784)
- Change `AttachmentBatch` to reset retry attempt counter for each S3 batch (#39979)
- Change featured tag recommendation criteria (#39567)

### Removed

- Remove inbox processing of collections of activities (#39932)
- Remove support for `Reject` and `Accept` of `QuoteRequest` that cannot be found by `id` (#39833)
- Remove deprecated `bin/update` script (#39443)
- Remove support for pre-Mastodon 4.3.0 cookies (#38918)

## Upgrade notes

To get the code for v4.7.0, use `git fetch && git checkout v4.7.0`.

> [!NOTE]
> As always, make sure you have backups of the database before performing any upgrades. If you are using docker-compose, this is how a backup command might look: `docker exec mastodon_db_1 pg_dump -Fc -U postgres postgres > name_of_the_backup.dump`

### Dependencies

External dependencies have not changed since v4.6.0.

- Ruby: 3.3 or newer
- PostgreSQL: 14 or newer
- Elasticsearch (recommended, for full-text search): 7.x (OpenSearch should also work)
- LibreTranslate (optional, for translations): 1.3.3 or newer
- Redis: 7.0 or newer
- Node: 22 or newer
- libvips: 8.13 or newer
- FFMpeg: 5.1 or newer

### Cookies from pre-4.3.0 Mastodon

This version drops compatibility with cookies issued by Mastodon v4.2 and earlier. This means that any user who has not visited your server after you updated to Mastodon 4.3 or newer will be logged out.

### Lengthy database migrations

This version includes very substantial database migrations. They do not require unusual update steps, but they can take a long time. Expect up to a couple hours for very large servers. These database migrations do not require downtime if you are migrating from Mastodon 4.6 and doing post-deployment migrations in a separate step as described in the upgrade instructions.

### Update steps

The following instructions are for updating from 4.6.6, 4.6.7-beta.1 or 4.6.7-rc.1.

If you are upgrading directly from an earlier release, please carefully read the upgrade notes for the skipped releases as well, as they often require extra steps such as database migrations. In particular, it is very important to read the [4.6.0 release notes](https://github.com/mastodon/mastodon/releases/tag/v4.6.0).

### Non-Docker

> [!TIP]
> The `charlock_holmes` gem may fail to build on some systems with recent versions of gcc.
If you run into this issue, try `BUNDLE_BUILD__CHARLOCK_HOLMES="--with-cxxflags=-std=c++17" bundle install`.

1. If you are using `rbenv`, [update the list of available versions](https://github.com/rbenv/ruby-build/wiki#updating-ruby-build) and install the proper Ruby version by doing `RUBY_CONFIGURE_OPTS=--with-jemalloc rbenv install` in the Mastodon install directory (e.g. `/home/mastodon/live`)
2. Install dependencies with `bundle install` and `yarn install --immutable`
3. Precompile the assets: `RAILS_ENV=production bundle exec rails assets:precompile`
4. Run the *pre-deployment* database migrations by specifying the `SKIP_POST_DEPLOYMENT_MIGRATIONS=true` environment variable: `SKIP_POST_DEPLOYMENT_MIGRATIONS=true RAILS_ENV=production bundle exec rails db:migrate`
5. Restart all Mastodon processes.
6. Run the *post-deployment* database migrations: `RAILS_ENV=production bundle exec rails db:migrate`

### When using Docker

1. Run the *pre-deployment* database migrations by specifying the `SKIP_POST_DEPLOYMENT_MIGRATIONS=true` environment variable: `docker-compose run --rm -e SKIP_POST_DEPLOYMENT_MIGRATIONS=true web bundle exec rails db:migrate`
2. Restart all Mastodon processes.
3. Run the *post-deployment* database migrations: `docker-compose run --rm web bundle exec rails db:migrate`
