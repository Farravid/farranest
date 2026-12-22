# v1.102.0

##  ⚠️ Breaking Changes (OPT-IN ONLY)

> [!Caution]
> For people always pulling the latest compose file, this is a *breaking change*!
> Disregarding the notes will result in (temporary) data loss!

### Background
In the past, we've seen many cases where people accidentally deleted their Postgres data by (unintentionally) deleting the docker volume (e.g., `docker compose down -v`).
This is unfortunate as there is *no* way to recover that data (if you don't have a backup, **MAKE BACKUPS!**).
We have been thinking about mounting the Postgres data to a local folder for a while but always hesitated, as this would break existing instances due to people not reading the change logs carefully. _However, there have been too many issues, and we ultimately decided to make that change._

### What do I have to do?
**Nothing**. You should only copy the compose file with every new release if we tell you to do so in the release notes. Generally, we don't recommend making changes to existing instances. If you have never had issues, attempting to migrate the data will put it at (an unnecessary) risk.

### I want to migrate my docker volume to a local folder
Unfortunately there isn't a "proper" way to export a docker volume.
The recommended method is to mount the volume and the directory (you want to copy your data to) to an arbitrary container, get a shell inside that container and copy the folder manually.

> [!Caution]
> Take backups before attempting this. Especially make sure you have a current database dump (`pg_dump`)

> [!Warning]
> Do *not* use a directory under `/mnt` for the postgres location if you are using WSL.
> Generally (on all operating systems) we recommend against using a network share for your database location. This is bound to break and cause all sorts of weird issues. 

If you would like to **_opt-in_** to this change, there is an additional environment variable in the `.env` file as well as a modification in your existing `docker-compose.yml` file.

#### `docker-compose.yml` file
```diff name="docker-compose.yml"
  database:
    container_name: immich_postgres
    image: registry.hub.docker.com/tensorchord/pgvecto-rs:pg14-v0.2.0@sha256:90724186f0a3517cf6914295b5ab410db9ce23190a2d9d0b9dd6463e3fa298f0
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_USER: ${DB_USERNAME}
      POSTGRES_DB: ${DB_DATABASE_NAME}
    volumes:
-      - pgdata:/var/lib/postgresql/data  
+      - ${DB_DATA_LOCATION}:/var/lib/postgresql/data
    restart: always

volumes:
- pgdata:
  model-cache:

```
#### `.env` file
```diff name=".env"
[...]
 DB_HOSTNAME=immich_postgres
 DB_USERNAME=postgres
 DB_DATABASE_NAME=immich
+DB_DATA_LOCATION=./postgres

```

## Highlights

Welcome to release version `v1.102.0` of Immich. We reached 30,000 stars!!! much for your continuous support. We are proud to bring you this release with a focus on QoL improvements and bug fixes across the web, mobile, and server. We hope you enjoy it. Some of the highlighted changes can be found below.

- In-app language settings
- Haptic feedback control
- Enhanced UI/UX on the album list page
- AV1 transcoding
- Choose between WebP and JPEG for thumbnails and previews
- Option to use embedded preview in RAW images
- Option to fill the screen with slideshows view

### In-app language settings

You can now keep your phone interface in a different language and have Immich's app in a different language with the new in-app language setting. It can be found in `Settings > Languages`. After making the change, the new language will propagate across the app.

![language-setting](https://github.com/immich-app/immich/assets/27055614/e83e712d-7a8c-4c98-9105-27ce31b42df9)

### Haptic feedback control

We added an option in the mobile app to disable haptic feedback. It can be found under `Settings > Preferences > Haptic Feedback`

![image](https://github.com/immich-app/immich/assets/27055614/94d5aaf2-d3ef-4d61-a3bb-108ea5539f8b)

### Web album page's UI/UX enhancement

#### Album Grouping

With this new feature, albums can now be grouped by year or owner (or not grouped at all). This can be very useful to not get lost when having a lot of albums, that even are sometimes similar.

![GroupFeature](https://github.com/immich-app/immich/assets/9944639/b0001ce5-3997-4b2b-8aeb-bb25eadceaa0)

- This works both on "Covers" and "List" views.

![GroupFeatureList](https://github.com/immich-app/immich/assets/9944639/60737a58-1f46-44c5-8935-c3cc4ad901d5)

- Albums are first grouped, then sorted inside of those groups.
- Group sorting can be either ascending or descending.
- `Group by` drop-down is located next to the `Sort by` one. The two buttons on the right are `Expand all` and `Collapse all`. They are not displayed when `No grouping` is selected.

![GroupByDropdown](https://github.com/immich-app/immich/assets/9944639/4e8e65b2-d373-49d2-9003-cf5ff6e26b48)

- Groups can be collapsed (saved in the local storage).

https://github.com/immich-app/immich/assets/9944639/a137fafd-805d-4e27-a3cc-dd982db29df5

#### Other UI Changes

- Album cards now display the month and year of the photos.
  * Same month and year: `Jan 2024`
  * Different months, same year: `Jan - Mar 2024`
  * Different year: `Sep 2023 - Feb 2024`
- Album cards now display the title over up to 2 lines. If the title is longer, it is cropped with an ellipsis (no change). 

![AlbumCard](https://github.com/immich-app/immich/assets/9944639/3350792e-85eb-4419-8701-1daafebe0b2e)

- "Edit Album" modal design has been slightly changed.

![EditAlbumModal](https://github.com/immich-app/immich/assets/9944639/c7e0f90c-863a-4169-aa06-c56eec650141)

#### Quality of Life

##### Album List

- The context menu now has 4 options: `Download`, `Edit`, `Share` and `Delete`.

![AlbumContextMenu](https://github.com/immich-app/immich/assets/9944639/9450c2ac-035a-4280-ada3-526ba5c93bab)

- The context menu can now be displayed by right-clicking on an album card.
- The context menu is now available on the list view (both `Edit` and `Remove` buttons have been removed).
- The context menu is now available on the "Sharing" page, with only 1 option: `Download`.
- The search feature now ignores accents.

##### Album View

- When one and only one photo is selected, the context menu now displays the option `Set as album cover`.

![SetAsAlbumCover](https://github.com/immich-app/immich/assets/9944639/94e15d78-3857-412d-92f2-9fc5e5e69909)


 
### AV1 transcoding

This release adds support for the next-gen AV1 format using the SVT-AV1 encoder. AV1 promises smaller files at the same quality as the other codecs we support, especially for high resolution videos. Note that client support for AV1 is more limited, so we recommend trying it on one (server-only) video and confirming it plays before transcoding your full library with it.

### New image settings

![image](https://github.com/immich-app/immich/assets/27055614/6042a2f9-2024-47d0-bb61-45b98a297f74)


Before this release, all preview images were JPEG, and all thumbnails were WebP. This is now customizable, so you can set them as you like. This also paves the way for adding other formats with minimal change.

There's also a new option to use the embedded preview in RAW images instead of converting the RAW image itself. This is particularly useful if the converted images from a camera don't look quite right or if you have custom-developed previews you'd like to use instead.

### Option to fill the screen with slideshows view

We added a new option in the slideshow settings to fill the screen with the slideshow view, this will give you a more immersive viewing experience.


<img width="700" src="https://github.com/immich-app/immich/assets/74269598/b8aabbdd-f8de-4f91-a462-b36f444392aa"/>

<img width="700" src="https://github.com/immich-app/immich/assets/74269598/ca833070-b5ff-4829-bddf-89a2f7a678fa"/>


- - - -

And as always, bugs are fixed, and many other improvements also come with this release.

Please consider supporting the project.

## Support

<p align="center">
<img src="https://media.giphy.com/media/LStqgGESXW8XnuCv5y/giphy.gif" width="250" title="SUPPORT THE PROJECT!"> 
</p>


If you find the project helpful, you can support Immich via the following channels.

- [Librepay](https://liberapay.com/alex.tran1502/)
- [buymeacoffee](https://www.buymeacoffee.com/altran1502)
- Bitcoin: 3QVAb9dCHutquVejeNXitPqZX26Yg5kxb7


It is a great way to let me know that you want me to continue developing and working on this project for years to come.


<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### ⚠️ Breaking Changes
* mount postgres folder to local directory by default in https://github.com/immich-app/immich/pull/8443
### 🗄️ Server
* fix(server): image config not being updated in https://github.com/immich-app/immich/pull/8579
* chore(server): better typing for system config key in https://github.com/immich-app/immich/pull/8580
* fix(server): x264/x265 params not being set correctly in https://github.com/immich-app/immich/pull/8587
* fix(server): hevc tag being set when copying a non-hevc stream in https://github.com/immich-app/immich/pull/8582
* feat(server,web): configure image format in https://github.com/immich-app/immich/pull/8581
* fix: `npm i` on Windows … in https://github.com/immich-app/immich/pull/8619
* fix(server): delete thumbnail for readonly asset in https://github.com/immich-app/immich/pull/8593
* fix(server): remove isWatched from DTO in https://github.com/immich-app/immich/pull/8598
* chore(server): remove unused method in https://github.com/immich-app/immich/pull/8639
* fix(server): require asset permission when creating an album with them in https://github.com/immich-app/immich/pull/8686
* Add AV1 transcoding support in https://github.com/immich-app/immich/pull/8491
* fix(server): prevent cross-library motion photo linking, made getByChecksum library specific in https://github.com/immich-app/immich/pull/8719
* fix(server): link motion photo with existing video asset in https://github.com/immich-app/immich/pull/8724
* fix(server): external library motion photo video asset handling in https://github.com/immich-app/immich/pull/8721
* (server) Allow setting the host address for the server & microservices in https://github.com/immich-app/immich/pull/8800
* feat(server): correlation id via injected logger in https://github.com/immich-app/immich/pull/8823
* chore: cleanup library watching in https://github.com/immich-app/immich/pull/8835
* feat(server): efficient full app sync in https://github.com/immich-app/immich/pull/8755
* chore: migrate to vitest in https://github.com/immich-app/immich/pull/7156
* chore(server): delete swap file in https://github.com/immich-app/immich/pull/8856
* Migrate ImmichLogger over to injected ILoggerRepository in https://github.com/immich-app/immich/pull/8855
* fix(server): correlationId in https://github.com/immich-app/immich/pull/8858
* feat(server): logging interceptor in https://github.com/immich-app/immich/pull/8859
* fix(server): storage usage calculation for motion photos in https://github.com/immich-app/immich/pull/8722
* refactor(server): immich-admin list-users in https://github.com/immich-app/immich/pull/8862
* fix(server): include archived images in face detection in https://github.com/immich-app/immich/pull/8892
* fix(server): skip invisible assets for thumbnail generation and ml in https://github.com/immich-app/immich/pull/8891
* refactor(server): sessions in https://github.com/immich-app/immich/pull/8915
* refactor(server): cookies in https://github.com/immich-app/immich/pull/8920
* feat(server): use embedded preview from raw images in https://github.com/immich-app/immich/pull/8773
### 📱 Mobile
* feat(mobile): add missing translations in https://github.com/immich-app/immich/pull/8537
* feat(mobile): include partner's photos on map in https://github.com/immich-app/immich/pull/8553
* feat(mobile): in app language selector in https://github.com/immich-app/immich/pull/8574
* Localizely: Translations update in https://github.com/immich-app/immich/pull/8584
* feat(mobile/web): add longer expirity for share link in https://github.com/immich-app/immich/pull/8617
* chore(mobile): move language setting to another file in https://github.com/immich-app/immich/pull/8726
* fix(mobile): show error details in the log when available in https://github.com/immich-app/immich/pull/8729
* fix(mobile): random logout in https://github.com/immich-app/immich/pull/8739
* feat(mobile): haptic feedback setting in https://github.com/immich-app/immich/pull/8723
* chore(mobile): update TODO comment in https://github.com/immich-app/immich/pull/8826
* chore(mobile): full width language change dropdown in https://github.com/immich-app/immich/pull/8806
* fix:(mobile): Updates old IMMICH text from the mobile settings modal in https://github.com/immich-app/immich/pull/8906
### 🖥️ Web
* feat(web): enhance ux/ui of the album list page in https://github.com/immich-app/immich/pull/8499
* fix(web): bypass the onStackAssets shortcut when only one is selected in https://github.com/immich-app/immich/pull/8559
* feat(web,a11y): slider accessibility improvements in https://github.com/immich-app/immich/pull/8479
* fix(web): concurrency link on jobs page in https://github.com/immich-app/immich/pull/8572
* fix(web): some settings not disabled when using config file in https://github.com/immich-app/immich/pull/8576
* fix(web): reset to default button always being shown in https://github.com/immich-app/immich/pull/8577
* feat(web): paste photo from clipboard in https://github.com/immich-app/immich/pull/8475
* feat(web): add search bar shortcuts in https://github.com/immich-app/immich/pull/8630
* chore(web): specify that HDR videos will always be transcoded in https://github.com/immich-app/immich/pull/8634
* feat(web,a11y): standardize the FullScreenModal UI in https://github.com/immich-app/immich/pull/8566
* chore(web): fixed typo expect instead of except in https://github.com/immich-app/immich/pull/8638
* feat(web): loop video thumbnails in https://github.com/immich-app/immich/pull/8662
* Allow moving in photo spheres using one touch input instead of two. in https://github.com/immich-app/immich/pull/8620
* chore(web): move BaseModal to callback pattern in https://github.com/immich-app/immich/pull/8696
* fix(web): ui tweaks in https://github.com/immich-app/immich/pull/8757
* fix(web): focus escaping from modals in https://github.com/immich-app/immich/pull/8730
* fix(web): fix scrollbar not allowing the user to go fully top or bottom in https://github.com/immich-app/immich/pull/8637
* fix(web): remove query parameter when clearing search in https://github.com/immich-app/immich/pull/8817
* fix(web): delete trashed item in https://github.com/immich-app/immich/pull/8821
* fix(web): album description height in https://github.com/immich-app/immich/pull/8818
* feat(web,a11y): consolidate BaseModal into FullScreenModal in https://github.com/immich-app/immich/pull/8787
* fix(web,a11y): remove autofocus from input fields in https://github.com/immich-app/immich/pull/8857
* feat(web): un-stack from the photos page ; fix stack count in https://github.com/immich-app/immich/pull/8419
* feat(web): add page up and page down shortcuts in https://github.com/immich-app/immich/pull/8910
* fix(web): notification number of people when editing faces in https://github.com/immich-app/immich/pull/7352
* feat(web): add an option to fill the screen with the slideshow view in https://github.com/immich-app/immich/pull/8909
### ⚡ CLI
* feat(cli): Implement logic for --skip-hash in https://github.com/immich-app/immich/pull/8561
### 📓 Documentation
* Make language gender neutral in https://github.com/immich-app/immich/pull/8535
* feat(docs): Add information about breaking changes in https://github.com/immich-app/immich/pull/8524
* docs: pre-existing postgres in https://github.com/immich-app/immich/pull/8549
* docs: pg_dumpall refinements in https://github.com/immich-app/immich/pull/8546
* feat(docs): update Unraid installation guide in https://github.com/immich-app/immich/pull/8540
* Fix typos: immcih -> immich in https://github.com/immich-app/immich/pull/8568
* Up-to-date information on the Smart Search feature in https://github.com/immich-app/immich/pull/8625
* feat(docs):New information for sharing partners in https://github.com/immich-app/immich/pull/8308
* Fix: Rename docker name in unraid setup docs in https://github.com/immich-app/immich/pull/8476
* docs: community projects in https://github.com/immich-app/immich/pull/8641
* docs: Pin to Postgres v14 in postgres-backup-local in https://github.com/immich-app/immich/pull/8665
* docs: add Immich Folder Album Creator in https://github.com/immich-app/immich/pull/8666
* adding podman quadlets documentation community project in https://github.com/immich-app/immich/pull/8684
* docs: fix earthdistance restore in https://github.com/immich-app/immich/pull/8692
* docs: fix typo in https://github.com/immich-app/immich/pull/8698
* docs(ml): update hardware acceleration doc in https://github.com/immich-app/immich/pull/8700
* docs: clarify details of connecting to backend for development in https://github.com/immich-app/immich/pull/8727
* Add lightroom plugin to community projects in https://github.com/immich-app/immich/pull/8736
* docs: document type of checksum stored in DB in https://github.com/immich-app/immich/pull/8737
* docs: DB queries cleanups in https://github.com/immich-app/immich/pull/8740
* docs: Add community project in https://github.com/immich-app/immich/pull/8759
* docs: note that uploads are disabled on demo app in https://github.com/immich-app/immich/pull/8786
* docs: files custom locations in https://github.com/immich-app/immich/pull/8627
* docs: community guides in https://github.com/immich-app/immich/pull/8812
* Docs: minor changes in https://github.com/immich-app/immich/pull/8814
* docs: update community Guide/Projects, small PG query updates in https://github.com/immich-app/immich/pull/8844
* add community project PSImmich in https://github.com/immich-app/immich/pull/8851
* docs: bunch of small changes in https://github.com/immich-app/immich/pull/8854
* docs: fix vectors grant... again in https://github.com/immich-app/immich/pull/8860
* Update oauth.md in https://github.com/immich-app/immich/pull/8794
* docs: link to storage label docs from storage template docs in https://github.com/immich-app/immich/pull/8911
### 🔨 Maintenance
* chore(deps): bump docker/setup-buildx-action from 3.2.0 to 3.3.0 in https://github.com/immich-app/immich/pull/8621
* chore(deps): update dependency eslint-plugin-unicorn to v52 in https://github.com/immich-app/immich/pull/8629
* feat(gh-templates): Require non-duplicate confirmation on FR in https://github.com/immich-app/immich/pull/8618
* fix(gh-templates): Add required label attribute in https://github.com/immich-app/immich/pull/8632
* feat(github): Create CODEOWNERS file in https://github.com/immich-app/immich/pull/8636
* chore: add to codeowners in https://github.com/immich-app/immich/pull/8640
* feat: Improve error handling for Install Script in https://github.com/immich-app/immich/pull/8422
* chore(deps): update node.js to 3fb85a6 in https://github.com/immich-app/immich/pull/8643
* chore(deps): update node.js to 7e22729 in https://github.com/immich-app/immich/pull/8644
* fix(deps): update typescript-projects in https://github.com/immich-app/immich/pull/8647
* Revert "fix(deps): update typescript-projects (#8647)" in https://github.com/immich-app/immich/pull/8650
* fix(deps): update typescript-projects in https://github.com/immich-app/immich/pull/8651
* chore(deps): update dependency @playwright/test to v1.43.0 in https://github.com/immich-app/immich/pull/8671
* chore(deps): update prom/prometheus docker digest to 4f6c47e in https://github.com/immich-app/immich/pull/8687
* fix(deps): update machine-learning in https://github.com/immich-app/immich/pull/8646
* fix(deps): update dependency pillow to v10.3.0 [security] in https://github.com/immich-app/immich/pull/8493
* chore: add code owner in https://github.com/immich-app/immich/pull/8701
* refactor: library e2e in https://github.com/immich-app/immich/pull/8693
* chore(deps): update grafana/grafana docker tag to v10.4.2 in https://github.com/immich-app/immich/pull/8731
* fix(deps): update dependency reflect-metadata to ^0.2.0 in https://github.com/immich-app/immich/pull/8784
* chore(deps): update mambaorg/micromamba:bookworm-slim docker digest to 4de6145 in https://github.com/immich-app/immich/pull/8828
* chore(deps): bump stumpylog/image-cleaner-action from 0.5.0 to 0.6.0 in https://github.com/immich-app/immich/pull/8841
* chore(deps): update dependency ruff to v0.3.6 in https://github.com/immich-app/immich/pull/8850
* fix(deps): update typescript-projects in https://github.com/immich-app/immich/pull/8834
* chore(deps): update base-image to v20240416 (major) in https://github.com/immich-app/immich/pull/8660
* chore(deps): update node.js to d328c7b in https://github.com/immich-app/immich/pull/8829
* chore(deps): update node.js to ec0c413 in https://github.com/immich-app/immich/pull/8833
* fix(deps): update dependency gunicorn to v22 [security] in https://github.com/immich-app/immich/pull/8863
* chore(deps): update registry.hub.docker.com/library/redis:6.2-alpine docker digest to 84882e8 in https://github.com/immich-app/immich/pull/8913
* chore(deps): update redis:6.2-alpine docker digest to 84882e8 in https://github.com/immich-app/immich/pull/8912
### Other changes
* chore: added 'logs' field to bug template in https://github.com/immich-app/immich/pull/8771
