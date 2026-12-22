<h1><picture>
  <source media="(prefers-color-scheme: dark)" srcset="./lib/assets/wordmark.dark.png?raw=true">
  <source media="(prefers-color-scheme: light)" srcset="./lib/assets/wordmark.light.png?raw=true">
  <img alt="Mastodon" src="./lib/assets/wordmark.light.png?raw=true" height="34">
</picture></h1>

## Upgrade overview

This release contains upgrade notes that deviate from the norm:

ℹ️ Requires assets recompilation

For more information, view the complete release notes and scroll down to the upgrade instructions section.

## Changelog

### Security

- Fix search index ingestion denial of service (#42329 and #42332)
- Updated dependencies

### Added

- Add support for `revoked` and `expires` to FEP-521a keypairs (#42194)

### Fixed

- Fix color of media modal boost button (#42342)
- Fix account gallery badges (#42340)
- Fix account names exceeding autosuggest width (#42334)

## Upgrade notes

To get the code for v5.0.2, use `git fetch && git checkout v5.0.2`.

> [!NOTE]
> As always, make sure you have backups of the database before performing any upgrades. If you are using docker-compose, this is how a backup command might look: `docker exec mastodon_db_1 pg_dump -Fc -U postgres postgres > name_of_the_backup.dump`

### Dependencies

External dependencies have not changed since v5.0.0.

- Ruby: 4.0
- PostgreSQL: 14 or newer
- Elasticsearch (recommended, for full-text search): 7.x (OpenSearch should also work)
- LibreTranslate (optional, for translations): 1.3.3 or newer
- Redis: 7.2 or newer
- Node: 24 or newer
- libvips: 8.13 or newer
- FFMpeg: 5.1 or newer

### Update steps

The following instructions are for updating from 5.0.1.

If you are upgrading directly from an earlier release, please carefully read the upgrade notes for the skipped releases as well, as they often require extra steps such as database migrations. In particular, it is very important to read the [5.0.0 release notes](https://github.com/mastodon/mastodon/releases/tag/v5.0.0).

### Non-Docker

> [!TIP]
> The `charlock_holmes` gem may fail to build on some systems with recent versions of gcc.
If you run into this issue, try `BUNDLE_BUILD__CHARLOCK_HOLMES="--with-cxxflags=-std=c++17" bundle install`.

1. Install dependencies with `bundle install` and `yarn install --immutable`
2. Precompile the assets: `RAILS_ENV=production bundle exec rails assets:precompile`
3. Restart all Mastodon processes.

### When using Docker

1. Restart all Mastodon processes.
