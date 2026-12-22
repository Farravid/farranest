# v1.133.0 - The Hot Summer Release


> [!CAUTION]
> # BREAKING CHANGES
> 
> 1. ## Mobile app version
>
>    Please make sure to have the mobile app and the server on the same version for this release. Older versions of the mobile app will not work correctly with version `v1.133.0` of the server. At the time of this release, the updated version of the mobile app should be available on the app stores.
>
>    
> 2. ## Upgrading the server from a very old release
>
>    As of 1.133.0, Immich only supports upgrading directly from 1.107.2 or later. If you’re trying to upgrade a version of Immich below this, please upgrade to 1.107.2 first and ensure Immich starts up successfully before continuing to the latest release.
>
>    
> 3. ## New database vector extension
>
>    We are migrating off the deprecated pgvecto.rs database extension to its successor [VectorChord](https://github.com/tensorchord/VectorChord), which comes with performance improvements in almost all aspects. This change is a major milestone we want to perform prior to the stable release.
>
> 
> Before making any other changes, please [back up your database](https://immich.app/docs/administration/backup-and-restore). While every effort has been made to make this migration as smooth as possible, there’s always a chance that something can go wrong.
>
> 
> After making a backup, please modify your `docker-compose.yml` file with the following information.

```diff
  [...] 

  database:
    container_name: immich_postgres
-   image: docker.io/tensorchord/pgvecto-rs:pg14-v0.2.0@sha256:739cdd626151ff1f796dc95a6591b55a714f341c737e27f045019ceabf8e8c52
+   image: ghcr.io/immich-app/postgres:14-vectorchord0.3.0-pgvectors0.2.0
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_USER: ${DB_USERNAME}
      POSTGRES_DB: ${DB_DATABASE_NAME}
      POSTGRES_INITDB_ARGS: '--data-checksums'
+     # Uncomment the DB_STORAGE_TYPE: 'HDD' var if your database isn't stored on SSDs
+     # DB_STORAGE_TYPE: 'HDD'
    volumes:
      # Do not edit the next line. If you want to change the database storage location on your system, edit the value of DB_DATA_LOCATION in the .env file
      - ${DB_DATA_LOCATION}:/var/lib/postgresql/data
-   healthcheck:
-     test: >-
-       pg_isready --dbname="$${POSTGRES_DB}" --username="$${POSTGRES_USER}" || exit 1;
-       Chksum="$$(psql --dbname="$${POSTGRES_DB}" --username="$${POSTGRES_USER}" --tuples-only --no-align
-       --command='SELECT COALESCE(SUM(checksum_failures), 0) FROM pg_stat_database')";
-       echo "checksum failure count is $$Chksum";
-       [ "$$Chksum" = '0' ] || exit 1
-     interval: 5m
-     start_interval: 30s
-     start_period: 5m
-   command: >-
-     postgres
-     -c shared_preload_libraries=vectors.so
-     -c 'search_path="$$user", public, vectors'
-     -c logging_collector=on
-     -c max_wal_size=2GB
-     -c shared_buffers=512MB
-     -c wal_compression=on
    restart: always

    [...]
```

If you deviated from the defaults of pg14 or pgvectors0.2.0, you must adjust the pg major version and pgvecto.rs version. If you are still using the default `docker.io/tensorchord/pgvecto-rs:pg14-v0.2.0` image, you can just follow the changes above. For example, if the previous image is `docker.io/tensorchord/pgvecto-rs:pg16-v0.3.0`, the new image should be `ghcr.io/immich-app/postgres:16-vectorchord0.3.0-pgvectors0.3.0` instead of the image specified in the diff.

After making these changes, you can start Immich as normal. Immich will make some changes to the DB during startup, which can take seconds to minutes to finish, depending on hardware and library size. In particular, it’s normal for the server logs to be seemingly stuck at `Reindexing clip_index` and `Reindexing face_index`for some time if you have over 100k assets in Immich and/or Immich is on a relatively weak server. If you see these logs and there are no errors, just give it time.

> [!IMPORTANT]
> Note: after switching to VectorChord, you should not downgrade Immich below 1.133.0.
> 


Please don’t hesitate to contact us here on GitHub or [Discord](https://discord.immich.app/) if you encounter migration issues.

## VectorChord FAQ

### I have a separate PostgreSQL instance shared with multiple services. How can I switch to VectorChord?

Please see [https://immich.app/docs/administration/postgres-standalone#migrating-to-vectorchord](https://immich.app/docs/administration/postgres-standalone#migrating-to-vectorchord) for migration instructions. The migration path will be different depending on whether you’re currently using pgvecto.rs or pgvector, as well as whether Immich has superuser DB permissions.

### What will happen if I upgrade Immich to 1.133.0 without changing the DB image?

Immich will auto-detect the vector extension available in the DB and continue to work without manual intervention. However, we will drop support for pgvecto.rs in a later release, so please switch at your convenience.

### I’m using a different deployment method than Docker Compose. How should I migrate?

If you’re using Immich through turnkey deployment methods such as TrueNAS apps, the respective maintainers will either perform the migration transparently or inform you of what to do if not.

### Why are so many lines removed from the `docker-compose.yml` file? Does this mean the health check is removed?

These lines are now incorporated into the image itself along with some additional tuning.

### What does this change mean for my existing DB backups?

The new DB image includes pgvector and pgvecto.rs in addition to VectorChord, so you can use this image to restore from existing backups that used either of these extensions. However, backups made after switching to VectorChord require an image containing VectorChord to restore successfully.

### Do I still need pgvecto.rs installed after migrating to VectorChord?

pgvecto.rs only needs to be available during the migration, or if you need to restore from a backup that used pgvecto.rs. For a leaner DB and a smaller image, you can optionally switch to an image variant that doesn’t have pgvecto.rs installed after you’ve performed the migration and started Immich: `ghcr.io/immich-app/postgres:14-vectorchord0.3.0`, changing the PostgreSQL version as appropriate.

### Why does it matter whether my database is on an SSD or an HDD?

These storage mediums have different performance characteristics. As a result, the optimal settings for an SSD are not the same as those for an HDD. Either configuration is compatible with SSD and HDD, but using the right configuration will make Immich snappier. As a general tip, we recommend users store the database on an SSD whenever possible.

### Can I use the new database image as a general PostgreSQL image outside of Immich?

It’s a standard PostgreSQL container image that additionally contains the VectorChord, pgvector, and (optionally) pgvecto.rs extensions. If you were using the previous pgvecto.rs image for other purposes, you can similarly do so with this image.

### If pgvecto.rs and pgvector still work, why should I switch to VectorChord?

VectorChord is faster, more stable, uses less RAM, and (with the settings Immich uses) offers higher-quality results than pgvector and pgvecto.rs. This translates to better search and facial recognition experiences. In addition, pgvecto.rs support will be dropped in the future, so changing it sooner will avoid disruption.

- - - - 

## Highlights

Welcome to the release `v1.133.0` of Immich, which is the hottest release yet for this summer, with more than 200 commits since the last version. This version brings you a new database extension, an even more optimized and faster timeline, more unified components on the web, some cool new features that have been requested for a long time, and many bug fixes and improvements. Let’s dive in!

* VectorChord database extension
* In-app notification
* Show map in albums view (web only)
* Locked folder
* Google Cast Support (web only)
* User detail page
* RTL text support on the web
* Performance improvement in web timeline
* Notable fix: thumbnail caching issue on the mobile app
* Notable fix: For users who use OAuth, you can now configure `TOKEN_ENDPOINT_AUTH_METHOD` to either `client_sect_post` or `client_secret_basic` after entering the `CLIENT_SECRET`
* Sneak peek

### In-app notification

Introducing an in-app, or internal, notification system. Previously, there was no way to notify you on the client if a database backup failed. Now, the failed backup will show up under a new notification section on the web. This mechanism paves the way for other helpful notifications, such as when a new album is shared with you or when new assets are added to a shared album, directly in the app.

<p align="center">
<img width="250" src="https://github.com/user-attachments/assets/fba2adee-f14b-43ef-b61e-359f7196fc12" />
<img width="250"  src="https://github.com/user-attachments/assets/d98b7aca-5890-42cf-bbc7-72f6eb8080ad" />
</p>


### Show map in albums view

On the web, you can now click this button to see the map view that shows the location of all the photos and videos in an album.

<p align="center">
<img width="350" src="https://github.com/user-attachments/assets/814c217c-58d7-44d0-abfe-06f063cdb0a2" />

<img width="800" src="https://github.com/user-attachments/assets/04c623d4-fb86-4b8b-9d9f-b1921caccccb" />
</p>

### Locked folder

Have you ever taken embarrassing selfies that you don’t want anyone to see, and worry that you could accidentally reveal them while showcasing your superb Immich library? **Locked folder** view got you covered, with a personal PIN code, and an option to use biometric verification on the mobile app. You can access the page from the sidebar on the web or in the `Library` page on the app

<p align="center">
<img width="350" src="https://github.com/user-attachments/assets/d0012b99-a77f-4d8f-a7b3-fb1d1728dfe0" />
</p>

https://github.com/user-attachments/assets/f0d33556-54db-44fa-88cb-10399cd2df2d

<p align="center">
<img width="550" src="https://github.com/user-attachments/assets/087a836c-0280-4391-bab5-69ecf2dbd2fe" />
)
</p>

You can select any assets and add them to the locked folder. They will only be shown in the locked folder view.

### Google Cast Support


We now have casting support! Immich now supports casting to Google Cast enabled devices like the Google Chromecast. This feature is currently only available on the web, with mobile app support coming in the near future. You can use images, videos and slideshows with casting. 

<p align="center">
<img width="400" alt="image" src="https://github.com/user-attachments/assets/2e7f10c1-ba38-482b-a46f-4dcecc0df13e" />


<img width="1163" alt="image" src="https://github.com/user-attachments/assets/db1e45ec-8395-4982-8600-8248a0e51cdc" />
</p>

> [!NOTE]
>
> Your Immich instance must be accessed through a public HTTPS endpoint in order for the casting device to successfully load media. Accessing the instance and casting from a private HTTPS endpoint (or an HTTP endpoint) will result in the cast receiver failing to load any media.


### User detail page

From the user management page of the admin view, you can now get a more in-depth view of individual users for their information, usage statistics, and which features they have enabled, etc, by clicking on the email from the user’s table

<p align="center">
<img width="500" alt="image" src="https://github.com/user-attachments/assets/4b951ee3-0322-4a20-8176-73e70d25453b" />

<img width="800" alt="image" src="https://github.com/user-attachments/assets/d936c01f-d4fd-45ee-9435-ee08837a6003" />
</p>

### RTL text support on the web

The web styling has been changed to accommodate RTL languages 

<img width="800" alt="image" src="https://github.com/user-attachments/assets/39fd9ded-f557-4538-b5f3-9ef79f593862" />

### Performance improvement in web timeline

Last time, we discussed thinking that the timeline performance has reached its prime and that adding more gains would be difficult. In this release, we managed to squeeze that gain like a ripe orange. 

The timeline will automatically cancel the requests to the server when you scroll very fast, displaying the thumbnails instantaneously when the scrolling stops. Previously, the web needed to finish the requests for the thumbnails being scrolled by, even if they are not displayed on the viewport. This change significantly reduces the load time. 

An additional optimization has been made to reduce the data packet for each thumbnail to about 30% of its original size. This optimization contributes to a greater loading speed on the timeline.

We hope you enjoy these impressive improvements.


### Sneak Peak

Besides the cool features and enhancements that made their way into the application, along with many bug fixes, our highest priority at the moment is moving toward the stable release. A big chunk of time and dedication from the team is now spent on improving the mobile app synchronization system, basically rewriting the flow and designing the data model from the ground up. At the same time, we’re working to properly allocate CPU-intensive tasks to background threads to avoid app stuttering and jerkiness when the data sync between the server and the mobile app happens.

Below is the chart result comparing the local album sync between the current version and the reworked version.

**Current version**
![image](https://github.com/user-attachments/assets/e105606e-dc31-494e-b28f-2ee6bbbb309c)


**Improved version**
![image](https://github.com/user-attachments/assets/d92aa2ca-2b35-4380-bee2-2257664472bf)


We are working hard to get it into the application in the coming months and are very excited about this new improvement.


Cheers!

The Immich Team

## Support Immich

<p align="center">

<img src="https://media.giphy.com/media/v1.Y2lkPTc5MGI3NjExbjY2eWc5Y2F0ZW56MmR4aWE0dDhzZXlidXRmYWZyajl1bWZidXZpcyZlcD12MV9pbnRlcm5hbF9naWZfYnlfaWQmY3Q9Zw/87CKDqErVfMqY/giphy.gif" width="450" title="SUPPORT THE PROJECT!"> 

</p>

If you find the project helpful, you can support Immich by purchasing a product key at https://buy.immich.app or purchase our merchandise at https://immich.store


<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🚨 Breaking Changes
* refactor: user avatar color in https://github.com/immich-app/immich/pull/17753
* chore: remove old memory lane implementation in https://github.com/immich-app/immich/pull/18000
* feat: vectorchord in https://github.com/immich-app/immich/pull/18042
### 🚀 Features
* feat: rtl in https://github.com/immich-app/immich/pull/17860
* feat: notifications in https://github.com/immich-app/immich/pull/17701
* feat(web): Map in albums & shared albums in https://github.com/immich-app/immich/pull/17906
* feat(server): visibility column in https://github.com/immich-app/immich/pull/17939
* feat: user pin-code in https://github.com/immich-app/immich/pull/18138
* feat(web): user detail page in https://github.com/immich-app/immich/pull/18230
* feat: locked/private view in https://github.com/immich-app/immich/pull/18268
* feat: add session creation endpoint in https://github.com/immich-app/immich/pull/18295
* feat(web): continue after login in https://github.com/immich-app/immich/pull/18302
* feat: bulk change description in https://github.com/immich-app/immich/pull/18288
* feat: locked view mobile in https://github.com/immich-app/immich/pull/18316
* feat(web): add support for casting in https://github.com/immich-app/immich/pull/18231
### 🌟 Enhancements
* feat: api response compression in https://github.com/immich-app/immich/pull/17878
* feat(mobile): Capitalize month names in asset grid in https://github.com/immich-app/immich/pull/17898
* feat: preload and cancel images with a service worker in https://github.com/immich-app/immich/pull/16893
* feat(mobile): save grid size on gesture resize in https://github.com/immich-app/immich/pull/17891
* feat(web): move duplicates controls above preview of duplicate images in https://github.com/immich-app/immich/pull/17837
* feat(server): JXL previews from DNG 1.7+ in https://github.com/immich-app/immich/pull/17861
* feat(web): responsive date group header height in https://github.com/immich-app/immich/pull/17944
* feat: configure token endpoint auth method in https://github.com/immich-app/immich/pull/17968
* feat: Add DB_SSL_MODE environment variable for Postgres sslmode in https://github.com/immich-app/immich/pull/18025
* feat(web): stat card tweaks in https://github.com/immich-app/immich/pull/18189
* feat(web): clear person birthdate in https://github.com/immich-app/immich/pull/18330
* fix(web): format dates with the locale preference in https://github.com/immich-app/immich/pull/18259
* feat(web): lighter timeline buckets in https://github.com/immich-app/immich/pull/17719
* feat(server): sort images in duplicate groups by date in https://github.com/immich-app/immich/pull/18347
* feat(server): lighter buckets in https://github.com/immich-app/immich/pull/17831
### 🐛 Bug fixes
* fix(web): Make date-time formatting follow locale in https://github.com/immich-app/immich/pull/17899
* fix(mobile): Share page URL in https://github.com/immich-app/immich/pull/17834
* fix(server): handle orientation of imported face regions in https://github.com/immich-app/immich/pull/18021
* fix: update assets when `duplicateId` is provided as `null` in https://github.com/immich-app/immich/pull/18071
* fix(mobile): empty translation placeholders in https://github.com/immich-app/immich/pull/18063
* fix(server): more robust person thumbnail generation in https://github.com/immich-app/immich/pull/17974
* fix(mobile): Remote video playback and asset download on Android with mTLS in https://github.com/immich-app/immich/pull/16403
* fix: z-index war in the asset viewer in https://github.com/immich-app/immich/pull/18091
* fix: properly work with languages with multiple scripts in https://github.com/immich-app/immich/pull/18167
* fix(web): user restore in https://github.com/immich-app/immich/pull/18188
* fix(server): vacuum after deleting people in https://github.com/immich-app/immich/pull/18299
* refactor(server): "on this day" memory creation in https://github.com/immich-app/immich/pull/18333
* fix(web): Make QR code colors solid in https://github.com/immich-app/immich/pull/18340
* fix: delay settings apply for slideshow popup in https://github.com/immich-app/immich/pull/18028
* fix(mobile): reduce stutter/jank on search pages in https://github.com/immich-app/immich/pull/18363
* fix(mobile): stale thumbnail cache in https://github.com/immich-app/immich/pull/18351
* fix(server): select main stream according to bitrate in https://github.com/immich-app/immich/pull/18375
* fix(mobile): do not continue on remote stream parse error in https://github.com/immich-app/immich/pull/18344
### 📚 Documentation
* fix: documentation - synology install docker link in https://github.com/immich-app/immich/pull/18084
* fix(docs): update nginx reverse proxy in https://github.com/immich-app/immich/pull/18104
* fix(docs): remove old patch versions from version switcher in https://github.com/immich-app/immich/pull/18130
* chore: update truenas install guide in https://github.com/immich-app/immich/pull/18142
* docs: face lift, botox x3 in https://github.com/immich-app/immich/pull/18184
* fix(docs): Update old jellyfin docs links in https://github.com/immich-app/immich/pull/18311
* chore: update docker-compose to add storage type configuration in https://github.com/immich-app/immich/pull/18415
* fix(docs): vchord migration in https://github.com/immich-app/immich/pull/18418
* chore: remove duplicate finder from community projects in https://github.com/immich-app/immich/pull/18424
* chore: update milestones in https://github.com/immich-app/immich/pull/18426
### 🌐 Translations
* chore(mobile): translate toast messages in https://github.com/immich-app/immich/pull/17964
* fix: add missing translations to face editor in https://github.com/immich-app/immich/pull/17993
* chore(web): update translations in https://github.com/immich-app/immich/pull/17817
* chore: add language requests from weblate in https://github.com/immich-app/immich/pull/18050
* chore(web): update translations in https://github.com/immich-app/immich/pull/18083
