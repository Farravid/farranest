# v3.0.0

Welcome to Immich `v3.0.0`!

After months of hard work from the team and our amazing contributors, we're thrilled to announce the next major version of Immich: `v3.0.0`!  🎉 

## Breaking changes

This release includes several breaking changes; read the full migration guide [here](https://immich.app/blog/v3-migration). *It's worth mentioning that many of the breaking changes are updates to API endpoints and affect only **third-party tools** that integrate with Immich's API*. For the vast majority of users, updating works exactly as it always has.

## How to update

> [!WARNING]
> `v3.0.0` drops support for pgvecto.rs. If you run Immich before `v1.133.0` and haven't done the migration step yet, see the migration guide here. https://docs.immich.app/install/upgrading/#migrating-to-vectorchord

First, update the `IMMICH_VERSION` in your `.env` file to `v3`:

```diff
- IMMICH_VERSION=v2
+ IMMICH_VERSION=v3
```

Then run the usual update commands:

```bash
docker compose pull && docker compose up -d
```

## Release candidates

If you missed it, `v3.0.0` was the first time we used release candidates, also known as prereleases. Release candidates are tested but not yet official releases of Immich, and they allow us to find and fix any outstanding bugs before a final release. If you would like to be notified about release candidates directly through Immich, you can change the release channel from "Stable" to "Release candidate" in the `Admin settings > Version check` options ([here](https://my.immich.app/admin/system-settings?isOpen=version-check)).

<img alt="New release channel option in version check settings" src="https://github.com/user-attachments/assets/fc8f6008-d486-4915-ad1b-feaddb856315" />

## New Merch

As part of this release, we're happy to announce we also have some new swag for you!

* Kids clothing: For those who are likely the reason for your Immich library's size
* Colored embroidery: We now have clothes with a full color embroidered Immich logo

<a href="https://immich.store/collections/immich-3-0">
<img width="1200" alt="immich-store (1)" src="https://github.com/user-attachments/assets/ce114e7b-1424-4eca-975d-b23debadb32b" />
</a>


Check it out now at [https://immich.store](https://immich.store/collections/immich-3-0)!

## Highlights

Now, let's get right into all the new features in this release:

* Mobile non-destructive editing
* Workflows (preview)
* Background backup improvement
* Recently added page
* Integrity checks
* Slideshow on mobile app 
* HLS and real-time video transcoding (preview)
* New video player for web
* Open photo in Immich as gallery on Android
* OCR on mobile app
* Upload asset directly to album on the mobile app
* Option to select image size when sharing on the mobile app
* Timeline performance improvement for browsing a large amount of assets in a single month

### Mobile non-destructive editing

<p align="center">
<img width="300" alt="image" src="https://github.com/user-attachments/assets/e9ddf97c-a4f8-42c1-9910-49ef3c8d4b0a" />
</p>


This is a follow-up to Image Editing on the web, which was released in `v2.5.0`. This feature allows you to make non-destructive edits to your photos inside of Immich. Until now, the mobile editor used a completely different system that created new assets instead of editing the photo in place.

With this update, we bring a new, easier-to-use editor to mobile devices that has the same features as the web version. You can now edit photos directly in the mobile app, including cropping, rotating, and adjusting your images without ever touching the original file. Similar to the web, edits are non-destructive, so you can revisit or revert them at any time. You can even make edits on mobile and then adjust them on the web later!

Some features from the previous mobile editing implementation have been removed including:

* Recoloring photos
* Editing live photos
* Editing local assets

We have plans to bring some of these capabilities back in future releases.

### Workflows (preview)

The first preview of Workflows is here! Workflows let you automate actions in your library by chaining triggers, filters, and actions together with a drag-and-drop builder. This is the foundation for many exciting automations to come, and we'd love your feedback as we continue building on it.

You can access the feature from [Utilities > Workflows](https://my.immich.app/workflows) on the web.

<img width="800"  alt="Workflows link on the utilities page" src="https://github.com/user-attachments/assets/db7e139e-89b0-481a-9a66-530a40dc175a" />


From there, you can either create a new blank workflow or browse the premade templates to get a basic understanding of how workflows can be used.

<p align="center">
<img width="400" alt="image" src="https://github.com/user-attachments/assets/23fdb017-e439-4221-9be8-a14bd690fa9b" />
</p>

#### Workflows editor

<img alt="Workflow editor with an example workflow" src="https://github.com/user-attachments/assets/c6a569de-d884-4bdb-8bb0-0ff2c805bfb9" />


In the workflows editor, you can switch between the Visual or JSON editor. The visual editor is nice for building out the workflow; the JSON editor is nice for sharing and receiving workflow content from others.

In each workflow, there is a ***trigger*** and a sequence of ***steps.***

* Trigger: this is the entry point of each workflow; when the trigger occurs, the steps are evaluated.
* Steps: they include Filters (conditions) and Actions (effects); they can be combined to produce the desired effect of the use case you aim for.

<p align="center">
<img width="400" alt="List of available workflow steps" src="https://github.com/user-attachments/assets/50e89454-2bf9-4d41-bfa6-fd54f8944ea3" />
</p>

#### Sharing a workflow

You can share the workflow you made with others in two ways: text and JSON. Text is nice for sharing on a forum or for show-and-tell content. JSON is nice for others to make an exact copy of your workflow's configuration.

You can copy the text in the workflows summary panel on the lower right of the screen

<p align="center">
<img width="400"  alt="workflow summary in text" src="https://github.com/user-attachments/assets/dda24c88-f403-4189-a57b-71f6da3816e7" />
</p>

You can share the JSON content from the copy workflows button in the app bar, switch to the JSON editor, or use the `Show schema` button in the context menu in the workflows list

<img  alt="JSON editor" src="https://github.com/user-attachments/assets/307297cc-36d6-477c-bd72-d52be1dec0c5" />

<img  alt="Show workflow schema" src="https://github.com/user-attachments/assets/b6efada4-44fc-4d35-9e24-0f143c003313" />


> [!NOTE]
> Please use this [discussion thread](https://github.com/immich-app/immich/discussions/29167) to propose new ideas of triggers and actions. We are looking for extensive feedback and suggestions from you all.

### Background backup improvements

Background backup on Android is now significantly more reliable. Previously, the background backup on Android was limited to newly taken photos. Now, the app uses a new periodic task scheduler, which allows you to upload your entire library in the background, and it plays nicer with Android's background execution limits, properly cleans up tasks, and warns you when battery optimization and notification settings might interfere with backups.

On iOS, the background refresh task now runs its sync and upload work in parallel, so uploads actually start within the short time window iOS allows.

<p align="center">
<img width="300"  alt="Enable backup option on mobile" src="https://github.com/user-attachments/assets/82be41f3-93b9-4231-9f91-53eb317bb3fe" />
</p>

### Recently added page

A new "Recently Added" page on the web and mobile lets you browse your library sorted by when assets were added to Immich, rather than when they were taken. This makes it easier to find what's new when browsing a new batch of imports. You can find the new page in the "Explore" tab on the web and in the "Search" tab on mobile.

<img width="798" height="220" alt="Recently added" src="https://github.com/user-attachments/assets/d4729864-f736-4554-a672-91861aad5f7f" />


### Integrity checks

The maintenance page has gotten a new addition: integrity reports! Immich will scan its directories on your file system, and compare it to what it has stored in its database. If there are deviations, they will be surfaced as 

* untracked, if there is a file in Immich's directories that Immich does not know of
* missing, if Immich references a file in its database that does not exist in that place (anymore)
* a checksum mismatch, if the checksum of the file on disk does not match the checksum Immich has stored for that file. Typically, this would happen through file corruption but could also be the result of a bad rename.

<img alt="Integrity report on the maintenance page showing a count of untracked and missing files, as well as checksum mismatches." src="https://github.com/user-attachments/assets/0e59537e-89b7-4d06-b5e6-731bb1e453c0" />

You can configure when and how long the job runs each night. 

<img width="800" alt="image" src="https://github.com/user-attachments/assets/13da49ac-5cfa-40a1-b852-b89b0ed7fff6" />


### Slideshow (mobile)

The slideshow experience comes to mobile! You can now sit back and let your photos and videos play across the screen, just like on the web.

<p align="center">
<img width="300" alt="Slideshow view on mobile" src="https://github.com/user-attachments/assets/b3325f3c-0505-405f-9b79-322f738030f4" />
</p>

### HLS and Real-Time Video transcoding (preview)

Immich can now transcode videos on-the-fly without needing to generate offline transcodes. This has been a long-requested feature with many benefits:

* Quality switching (both manual and automatic)
* Transcoding to the best codecs supported by the client
* Lower storage overhead when offline transcoding is disabled
* HDR for compatible clients (not implemented yet)
* Remuxing rather than transcoding the original when bandwidth allows it (not implemented yet)

Please note that this feature is still experimental and can change behavior from version to version. It's currently only implemented in the web app, with the mobile app implementation in progress.

To enable real-time transcoding, go to the [video transcoding settings](https://my.immich.app/admin/system-settings?isOpen=video-transcoding+realtime-transcoding) (scroll down). Offline transcoding isn't directly affected by enabling it, so if you'd like to disable offline transcoding, you should also adjust the transcode policy. 


> [!NOTE]
> For assets imported prior to v3, you will also need to re-run Metadata Extraction in the job panel for them to be re-processed.


<img alt="HLS Transcoding settings" src="https://github.com/user-attachments/assets/6313ea40-ae1a-4495-aaea-212ef67fd338" />

Keep in mind that your server needs to be powerful enough to transcode in real-time for this feature to work well. Hardware acceleration is recommended, but not required, when using this feature.

### New video player for web

A new custom video player on the web app ensures all your devices share the same controls and layout, matching the Immich design. Some basic functions, like changing the playback rate, are available. This should also fix a lot of the problems on iOS, where the OS's controls are hidden behind the Immich navbar.

### Open photos in Immich as a gallery on Android

Immich can now act as a gallery/image viewer app on Android. Tap a photo or video in another app, choose Immich, and it opens directly in the asset viewer with options to share the file or upload it to your library.

This is the first iteration of the feature, and refinements to how Immich recognizes files that are already in your library are on the way

<img width="350" alt="image" src="https://github.com/user-attachments/assets/f98c2a65-1b84-4580-a7af-ead54ab737d8" />
<img width="350" alt="image" src="https://github.com/user-attachments/assets/fb783bed-c6c4-4634-af71-c2e888274121" />


### OCR on the mobile app

The asset viewer now has a toggle that highlights recognized text in a photo, and you can select and copy it directly from the image.

<p align="center">
<img width="350" alt="OCR in the mobile app" src="https://github.com/user-attachments/assets/5f870d38-53a5-4b05-9dba-5d8838b86934" />
</p>

### Upload assets directly to an album on mobile

You can now upload local photos directly to an album in the mobile app, including from the asset bottom sheet, instead of uploading first and organizing later. A small change that removes a lot of friction from the backup-and-organize flow.

### Select image size when sharing on mobile

When sharing photos from the mobile app, you can now choose the image size before sending; it is handy for keeping shared files small for messaging apps while preserving the option to share at full quality when needed.

You can change the default behavior in the `App Settings > Preferences`

<p align="center">
<img width="350"  alt="Share file's size settings" src="https://github.com/user-attachments/assets/fe1c95d7-39e4-4c25-8981-dea4d07fce5a" />
</p>

You can also pick the option when sharing on-the-fly by long pressing the `Share` button

<p align="center">
<img width="350"  alt="On-the-fly picker" src="https://github.com/user-attachments/assets/667b79a7-efac-462b-8736-9e674e083d6b" />
</p>

### Timeline performance Improvements

Browsing months with a large number of assets is now dramatically smoother and prevents the browser tab from locking up when your instance encounters that scenario.


## Support Immich

<p align="center">

<img src="https://media.giphy.com/media/v1.Y2lkPTc5MGI3NjExbjY2eWc5Y2F0ZW56MmR4aWE0dDhzZXlidXRmYWZyajl1bWZidXZpcyZlcD12MV9pbnRlcm5hbF9naWZfYnlfaWQmY3Q9Zw/87CKDqErVfMqY/giphy.gif" width="450" title="SUPPORT THE PROJECT!">

</p>


If you find the project helpful, you can support Immich by purchasing a product key at <https://buy.immich.app> or our merchandise at <https://immich.store>

<!-- Release notes generated using configuration in .github/release.yml at v3.0.0 -->

## What's Changed
### 🚨 Breaking Changes
* refactor!: migrate class-validator to zod in https://github.com/immich-app/immich/pull/26597
* refactor!: remove replace asset in https://github.com/immich-app/immich/pull/27022
* refactor!: remove my shared link dto in https://github.com/immich-app/immich/pull/27023
* chore!: remove deprecated env variables in https://github.com/immich-app/immich/pull/27802
* chore!: remove getRandom api endpoint in https://github.com/immich-app/immich/pull/27780
* chore!: remove unused token response param in https://github.com/immich-app/immich/pull/27805
* refactor: yeet old timeline in https://github.com/immich-app/immich/pull/27666
* chore!: remove old timeline sync endpoints in https://github.com/immich-app/immich/pull/27804
* chore!: remove deviceId and deviceAssetId in https://github.com/immich-app/immich/pull/27818
* chore!: rename API key schemas in https://github.com/immich-app/immich/pull/27828
* chore!: remove without assets in https://github.com/immich-app/immich/pull/27835
* fix: oauth issuerUrl validation in https://github.com/immich-app/immich/pull/27848
* fix!: do not allow insecure oauth requests by default in https://github.com/immich-app/immich/pull/27844
* fix!: set duration to null when not present in https://github.com/immich-app/immich/pull/26982
* chore!: remove /api/server/theme endpoint in https://github.com/immich-app/immich/pull/27880
* chore!: migrate album owner to album_user in https://github.com/immich-app/immich/pull/27467
* refactor!: change number to integer types in https://github.com/immich-app/immich/pull/27912
* refactor(server)!: move correlationId to X-Correlation-ID response header in https://github.com/immich-app/immich/pull/28139
* refactor(server)!: remove redundant error and statusCode fields from error responses in https://github.com/immich-app/immich/pull/28140
* chore(server)!: drop pgvecto.rs support in https://github.com/immich-app/immich/pull/28159
* chore!: duration in milliseconds in https://github.com/immich-app/immich/pull/28003
* refactor(server)!: sanitize error messages to avoid leaking resource details in https://github.com/immich-app/immich/pull/28154
* refactor(server)!: structured validation error responses in https://github.com/immich-app/immich/pull/28204
* feat(server)!: add isOwned filter to albums API in https://github.com/immich-app/immich/pull/28213
* chore(ml)!: require numpy 2.4 in https://github.com/immich-app/immich/pull/28158
* fix(deps): update dependency nestjs-otel to v8 in https://github.com/immich-app/immich/pull/27863
* chore(ml)!: remove deprecated envs in https://github.com/immich-app/immich/pull/28326
* chore(server)!: remove libopus enum in https://github.com/immich-app/immich/pull/28325
* refactor!: remove asset faces from AssetResponseDto in https://github.com/immich-app/immich/pull/27779
* refactor(server)!: drop empty string to null conversion in https://github.com/immich-app/immich/pull/28808
* refactor(server)!: remove changeExpiryTime in https://github.com/immich-app/immich/pull/28816
* refactor!: disallow star rating < 1 in https://github.com/immich-app/immich/pull/27896
* fix!: search endpoints visibility can be omitted in https://github.com/immich-app/immich/pull/29385
### 🫥 Deprecated Changes
* refactor(server): deprecate PUT routes in favor of PATCH in https://github.com/immich-app/immich/pull/28859
### 🔒 Security
* fix: run profile picture through thumbnail pipeline in https://github.com/immich-app/immich/pull/27890
### 🚀 Features
* feat: mobile editing in https://github.com/immich-app/immich/pull/25397
* feat: album map markers endpoint in https://github.com/immich-app/immich/pull/27830
* feat(server): added backchannel logout api endpoint in https://github.com/immich-app/immich/pull/26235
* feat(server): add OIDC logout URL override option in https://github.com/immich-app/immich/pull/27389
* feat: android periodic work manager task in https://github.com/immich-app/immich/pull/23563
* feat(web): custom video player controls in https://github.com/immich-app/immich/pull/26183
* feat(web): add full-path search mode to UI in https://github.com/immich-app/immich/pull/26758
* feat: recently added assets page in https://github.com/immich-app/immich/pull/28272
* feat(mobile): slideshow view in https://github.com/immich-app/immich/pull/28421
* feat(mobile): "Add Tags" asset multiselect option in https://github.com/immich-app/immich/pull/26269
* feat: workflows & plugins in https://github.com/immich-app/immich/pull/26727
* feat(server): hls with real-time transcoding in https://github.com/immich-app/immich/pull/28230
* feat(web): hls player in https://github.com/immich-app/immich/pull/28312
* feat(mobile): Android. Immich as a gallery / image viewer app in https://github.com/immich-app/immich/pull/26109
* feat: user upload heatmap in https://github.com/immich-app/immich/pull/28593
* feat(mobile): ocr support in https://github.com/immich-app/immich/pull/26523
* feat: geolocation workflow filter in https://github.com/immich-app/immich/pull/28961
* feat: image quality option in sharing in https://github.com/immich-app/immich/pull/28918
* feat: integrity check jobs (missing files, untracked files, checksums) in https://github.com/immich-app/immich/pull/24205
* feat: new feature message in https://github.com/immich-app/immich/pull/29388
### 🌟 Enhancements
* feat(web): persist state of file path information in details panel in https://github.com/immich-app/immich/pull/27770
* feat: commands in https://github.com/immich-app/immich/pull/27546
* feat: upgrade immich/ui in https://github.com/immich-app/immich/pull/27792
* feat: filter users on share in https://github.com/immich-app/immich/pull/27732
* fix(server): render storage template date/time tokens in UTC (#24350) in https://github.com/immich-app/immich/pull/26917
* feat(web): lazy load library and server statistics in https://github.com/immich-app/immich/pull/26406
* feat: sort users alphabetically when adding to album in https://github.com/immich-app/immich/pull/27731
* feat: auth logout page in https://github.com/immich-app/immich/pull/27831
* chore: improve randomness of /search/random endpoint in https://github.com/immich-app/immich/pull/27531
* feat: dynamic languages in https://github.com/immich-app/immich/pull/27869
* feat: cache shared link in https://github.com/immich-app/immich/pull/27889
* feat(server): add configurable OAuth prompt parameter in https://github.com/immich-app/immich/pull/26755
* feat(server): add MPO file type support in https://github.com/immich-app/immich/pull/27963
* feat(mobile): action bottom sheet on map timeline in https://github.com/immich-app/immich/pull/27515
* feat(server): track video metadata in https://github.com/immich-app/immich/pull/28023
* feat(enhancement): Navigate stack with up and down arrow keys in https://github.com/immich-app/immich/pull/27854
* fix(web): migrate people management component to page, enabling tooltips in https://github.com/immich-app/immich/pull/26971
* chore(mobile): add box shadow to asset details in https://github.com/immich-app/immich/pull/27510
* feat: hide hidden person from memories in https://github.com/immich-app/immich/pull/20877
* feat(mobile): increased tap area on video player overlay in https://github.com/immich-app/immich/pull/27269
* feat(web): Add metadata overlay to slideshow in https://github.com/immich-app/immich/pull/24627
* feat(web): add individual filter removal from search result chips in https://github.com/immich-app/immich/pull/28166
* feat(mobile): trash/restore all in https://github.com/immich-app/immich/pull/28116
* feat: display more info in asset viewer in https://github.com/immich-app/immich/pull/24630
* feat(server): allow subpaths for machine learning URL in https://github.com/immich-app/immich/pull/28427
* feat(ui): Shared URL input configuration in https://github.com/immich-app/immich/pull/27105
* refactor: enhance shared link UI and functionality in https://github.com/immich-app/immich/pull/26464
* feat: upload and add local asset directly to album in https://github.com/immich-app/immich/pull/28123
* feat: Selectable metadata in duplicates utility with diffing in https://github.com/immich-app/immich/pull/26328
* fix: improve form control focus visibility in https://github.com/immich-app/immich/pull/28512
* feat: command for user pages in https://github.com/immich-app/immich/pull/28554
* refactor: use ControlBar UI Library component in https://github.com/immich-app/immich/pull/28567
* feat: workflow template in https://github.com/immich-app/immich/pull/28553
* feat(mobile): improve downloading algorithm for sharing in https://github.com/immich-app/immich/pull/27312
* feat: search by album name and id in https://github.com/immich-app/immich/pull/28672
* feat: upload local assets to album from bottom sheet in https://github.com/immich-app/immich/pull/28531
* feat: places in context search in https://github.com/immich-app/immich/pull/28768
* feat: minimum face count per user in https://github.com/immich-app/immich/pull/27452
* feat: show notification and battery optimization warning in https://github.com/immich-app/immich/pull/26610
* feat: workflows drag and drop enhancements in https://github.com/immich-app/immich/pull/28764
* feat(mobile): min face count per-user in https://github.com/immich-app/immich/pull/28805
* refactor(server): allow -1 rating again in https://github.com/immich-app/immich/pull/28886
* feat(web): warn before overwriting existing locations in geolocation utility in https://github.com/immich-app/immich/pull/28840
* feat: warn if microservices worker is missing in https://github.com/immich-app/immich/pull/28869
* fix(web): show album names in duplicate review in https://github.com/immich-app/immich/pull/29080
* feat: keyboard seeking for new video player in https://github.com/immich-app/immich/pull/29208
* feat(web): Add text-white-shadow to elements and increase the shadows effect in https://github.com/immich-app/immich/pull/29165
* feat: webhook workflow action in https://github.com/immich-app/immich/pull/29258
* feat: integrity checks admin settings in https://github.com/immich-app/immich/pull/29406
### 🐛 Bug fixes
* fix(web): center images in RTL layouts (#27678) in https://github.com/immich-app/immich/pull/27753
* fix(mobile): add keys for person tiles in search in https://github.com/immich-app/immich/pull/27689
* fix(web): selection clearing on preview in https://github.com/immich-app/immich/pull/27702
* fix: asset multi select download shortcut in https://github.com/immich-app/immich/pull/27784
* fix(web): add partner photo to album from multiselect in https://github.com/immich-app/immich/pull/27767
* fix: redirect original in https://github.com/immich-app/immich/pull/27759
* fix: make web build stage deterministic in https://github.com/immich-app/immich/pull/27823
* fix(web): svelte regression - cancel video preview fetch when bind:this is cleared early in https://github.com/immich-app/immich/pull/27713
* fix(web): stale adaptive image when original overlays preview in https://github.com/immich-app/immich/pull/27621
* fix(mobile): readonly redirect when not logged in in https://github.com/immich-app/immich/pull/27728
* fix(web): close edit faces panel on Escape key press in https://github.com/immich-app/immich/pull/27519
* fix(oauth): normalize email claim to lowercase and trim before account lookup and registration in https://github.com/immich-app/immich/pull/26841
* fix(web): use event for zooming out after opening face editor in https://github.com/immich-app/immich/pull/27789
* fix: sanitize filenames before adding to zip in https://github.com/immich-app/immich/pull/27893
* fix(server): require at least one field to be set when updating memory in https://github.com/immich-app/immich/pull/27842
* fix(web): compute hashes for uploads in chunks in https://github.com/immich-app/immich/pull/27878
* fix(web): fix stale album page load in https://github.com/immich-app/immich/pull/27825
* fix(web): prevent interaction with detail panel behind person side panel in https://github.com/immich-app/immich/pull/27309
* fix: show neon light in https://github.com/immich-app/immich/pull/27994
* fix(mobile): zero exposure in https://github.com/immich-app/immich/pull/28017
* fix(mobile): clear local data on forced logout in https://github.com/immich-app/immich/pull/27957
* fix(mobile): enable autoplay for motion photos in video viewer in https://github.com/immich-app/immich/pull/27961
* fix(mobile): thumbnail transition to asset viewer in https://github.com/immich-app/immich/pull/27850
* fix: jump to timeline on new auto_router update in https://github.com/immich-app/immich/pull/28022
* fix(mobile): delete assets on trash empty, Android in https://github.com/immich-app/immich/pull/26070
* fix(ml): handle empty/corrupt images in face detection in https://github.com/immich-app/immich/pull/27391
* fix(web): refresh memories hourly in https://github.com/immich-app/immich/pull/28114
* fix(web): large files: better handling of asset deletions in https://github.com/immich-app/immich/pull/28117
* fix(web): double video playback on map timeline in https://github.com/immich-app/immich/pull/28090
* fix(mobile): suppress asset stack UI in trash timeline in https://github.com/immich-app/immich/pull/26536
* fix(web): timeline scroll when pressing back from stacked asset in https://github.com/immich-app/immich/pull/28163
* fix(server): selectively apply metadata bitstream filter for video thumbnails in https://github.com/immich-app/immich/pull/28162
* fix(web): fix shared link /s/photos.* navigation after password login in https://github.com/immich-app/immich/pull/27788
* fix(ml): respect time zone for logs in cuda container in https://github.com/immich-app/immich/pull/28155
* fix: librknnrt permissions in machine-learning in https://github.com/immich-app/immich/pull/28216
* fix(server): validate duplicate group ownership before dismissal in https://github.com/immich-app/immich/pull/28221
* fix(web): correct timeline yesterday label across month boundaries in https://github.com/immich-app/immich/pull/28183
* fix(mobile): show lens info without lens name in https://github.com/immich-app/immich/pull/28234
* fix: stale person name after merge in https://github.com/immich-app/immich/pull/28222
* fix(web): shared album avatars opening modal in https://github.com/immich-app/immich/pull/26719
* fix(mobile): prevent asset loading issues when changing page or when closing memories in https://github.com/immich-app/immich/pull/27596
* fix(mobile): correct filter default and UI desync in similar photos search in https://github.com/immich-app/immich/pull/27516
* fix(server): hide isFavorite from partner asset sync stream in https://github.com/immich-app/immich/pull/28035
* fix(mobile): restore notification plugin init in https://github.com/immich-app/immich/pull/28284
* fix(mobile): mounted check before setState in album sync action in https://github.com/immich-app/immich/pull/28300
* fix(mobile): avoid duplicate assets in album view in https://github.com/immich-app/immich/pull/28152
* fix(mobile): Deduplicate assets in person view timeline in https://github.com/immich-app/immich/pull/26723
* fix(deployment): remove unneeded volume in https://github.com/immich-app/immich/pull/28307
* fix: mobile upload duration type in https://github.com/immich-app/immich/pull/28362
* fix: deep link for assets when asset viewer already open in https://github.com/immich-app/immich/pull/27971
* fix: kekab icon colors in light mode in https://github.com/immich-app/immich/pull/28366
* fix: indexes on remote_asset_entity in https://github.com/immich-app/immich/pull/28264
* fix(mobile): clear linkedRemoteAlbumId in reset() so FK refs dont dangle in https://github.com/immich-app/immich/pull/28382
* fix: ignore icc profile make and model in https://github.com/immich-app/immich/pull/28412
* fix(mobile): don't block app open on slow validateAccessToken in https://github.com/immich-app/immich/pull/28405
* fix(mobile): add restore option to trashed assets in https://github.com/immich-app/immich/pull/27442
* fix(mobile): use correct delete action in https://github.com/immich-app/immich/pull/26575
* fix(server): dedupe database backup jobs in https://github.com/immich-app/immich/pull/28341
* fix(mobile): cronet buffer overflow on compressed thumbnails in https://github.com/immich-app/immich/pull/28439
* fix(mobile): cronet thumbnail buffer overflow regression from #28439 in https://github.com/immich-app/immich/pull/28450
* fix(mobile): mounted check in ThumbnailTile hero flight listener in https://github.com/immich-app/immich/pull/28451
* fix(mobile): don't force-unwrap nil localizedTitle in ios getAlbums in https://github.com/immich-app/immich/pull/28452
* fix(web): work around Chrome HDR image seam lines during zoom in https://github.com/immich-app/immich/pull/27715
* fix(ios): respect status bar scroll to top in timeline views in https://github.com/immich-app/immich/pull/28469
* fix(mobile): asset viewer stuck on spinner after rotation in https://github.com/immich-app/immich/pull/28019
* fix(web): timeline stuttering with many assets in 1 day in https://github.com/immich-app/immich/pull/28509
* fix(mobile): preserve zoom level during image loading and live photo playback in https://github.com/immich-app/immich/pull/27960
* fix(ml): stabilize MIGraphX inference in https://github.com/immich-app/immich/pull/28444
* fix: await sync asset v2 in https://github.com/immich-app/immich/pull/28569
* fix: strip metadata from timeline responses for shared links without exif sharing in https://github.com/immich-app/immich/pull/28644
* fix: Refresh local album overview page after asset deletion in https://github.com/immich-app/immich/pull/28586
* fix(server): prevent locked assets from leaking to partners in https://github.com/immich-app/immich/pull/28652
* refactor(web): replace per-asset viewport proximity with day-tier active indices in https://github.com/immich-app/immich/pull/28597
* fix: timeline scroll flicker in https://github.com/immich-app/immich/pull/28653
* fix: api repositories using stale endpoint in https://github.com/immich-app/immich/pull/28667
* fix: disallow cross origin/non http protocols for continueUrl on login in https://github.com/immich-app/immich/pull/28706
* fix(web): skip thumbhash fade for offscreen thumbnails in https://github.com/immich-app/immich/pull/27335
* fix(web): prevent partner assets from being selected in geolocation utility in https://github.com/immich-app/immich/pull/28737
* fix(mobile): invisible ink splashes in asset sheet in https://github.com/immich-app/immich/pull/28756
* fix!: unauthorized face creation in https://github.com/immich-app/immich/pull/28561
* fix(mobile): proper background task cleanup in https://github.com/immich-app/immich/pull/28694
* fix(cli): prevent out-of-memory on file upload due to undici storing the request body in https://github.com/immich-app/immich/pull/28723
* fix: error log on aborted uploads in https://github.com/immich-app/immich/pull/28806
* fix(server): respect timezone in iso date string encoding in https://github.com/immich-app/immich/pull/28810
* test: fix tests when OpenVINO provider is available in https://github.com/immich-app/immich/pull/28802
* fix(mobile): run iOS bg task phases in parallel in https://github.com/immich-app/immich/pull/28293
* fix: error handling in https://github.com/immich-app/immich/pull/28843
* fix: cross isolate drift watchers in https://github.com/immich-app/immich/pull/28862
* fix: reload timeline on group by setting change in https://github.com/immich-app/immich/pull/28864
* fix(web): use irot/imir tags for HEIF Orientation in https://github.com/immich-app/immich/pull/27820
* fix: detail panel faces reactivity issues in https://github.com/immich-app/immich/pull/28910
* fix(server): hide isFavorite from album asset sync stream in https://github.com/immich-app/immich/pull/28923
* fix(mobile): show memory and folder dates in local time in https://github.com/immich-app/immich/pull/28941
* fix(mobile): show error when creating an album fails in https://github.com/immich-app/immich/pull/28942
* fix(mobile): add album picker to archive bottom sheet in https://github.com/immich-app/immich/pull/28953
* fix: normalize diacritics in person name search in Web & Mobile in https://github.com/immich-app/immich/pull/28887
* fix(web): Prevent face editor from closing when dismissing tag confirmation in https://github.com/immich-app/immich/pull/28900
* fix(mobile): map timeline layout crash in https://github.com/immich-app/immich/pull/28878
* fix(mobile): deduplicate people in asset details panel in https://github.com/immich-app/immich/pull/28972
* fix(mobile): keep timezone when editing asset date time in https://github.com/immich-app/immich/pull/28978
* fix(mobile): stale details after editing asset date in https://github.com/immich-app/immich/pull/28977
* fix(mobile): show albums whose assets are all trashed in https://github.com/immich-app/immich/pull/28985
* fix(mobile): give android notification channels proper names in https://github.com/immich-app/immich/pull/28986
* fix: Improving scroll behavior on image stacks that overflow the screen in https://github.com/immich-app/immich/pull/28885
* fix(web): focus on scrollable element on load in https://github.com/immich-app/immich/pull/29004
* fix(mobile): show like and comment options on album photo deep links in https://github.com/immich-app/immich/pull/29020
* fix(web): correctly handle person search with more than 100 results in https://github.com/immich-app/immich/pull/29002
* fix(web): prevent upload status panel from overlapping album action bar in https://github.com/immich-app/immich/pull/29044
* fix(web): error loading image state in https://github.com/immich-app/immich/pull/29058
* fix(web): show asset arrows in https://github.com/immich-app/immich/pull/29010
* fix(server): hide partner archived asset locations from map in https://github.com/immich-app/immich/pull/29028
* fix: lock transcoding options in https://github.com/immich-app/immich/pull/29076
* fix(server): do not merge metadata when multiple duplicates are kept in https://github.com/immich-app/immich/pull/29035
* fix: integrity report checksum query in https://github.com/immich-app/immich/pull/29136
* fix: map settings in https://github.com/immich-app/immich/pull/29134
* fix: too strict cron expression validation in https://github.com/immich-app/immich/pull/29138
* fix(web): respect local timezone when building date range for search in https://github.com/immich-app/immich/pull/29128
* fix(web): language selector in https://github.com/immich-app/immich/pull/29065
* fix: update datetimeRelative description to minutes instead of seconds in https://github.com/immich-app/immich/pull/29137
* fix: video thumbnail quality sharing in https://github.com/immich-app/immich/pull/29104
* fix(mobile): stop sync albums crashing on the main isolate in https://github.com/immich-app/immich/pull/29133
* fix(mobile): show memories with no showAt/hideAt in the timeline lane in https://github.com/immich-app/immich/pull/29158
* fix(mobile): keep toasts off the dynamic island when keyboard is open in https://github.com/immich-app/immich/pull/29159
* fix(server): skip existing users when sharing albums in https://github.com/immich-app/immich/pull/28884
* fix: web i18n in https://github.com/immich-app/immich/pull/29175
* fix(web): shift+click on GPS asset extends range selection in geolocation utility in https://github.com/immich-app/immich/pull/29022
* fix(server): allow non-utc datetime offsets in https://github.com/immich-app/immich/pull/29186
* fix: remove local-only step ids from workflow json in https://github.com/immich-app/immich/pull/29188
* fix: asset type filter in https://github.com/immich-app/immich/pull/29190
* fix(mobile): prevent duplicate login pages for unauthenticated share intent warm start in https://github.com/immich-app/immich/pull/29054
* fix(mobile): refresh memories on resume and day change in https://github.com/immich-app/immich/pull/28983
* fix(mobile): re-lock locked folder when the app is backgrounded in https://github.com/immich-app/immich/pull/29089
* fix(mobile): endless spinner on album selection when device has no albums in https://github.com/immich-app/immich/pull/28994
* fix: rc version check in https://github.com/immich-app/immich/pull/29194
* fix: detail panel people reactivity and iterator consumption in https://github.com/immich-app/immich/pull/29250
* fix(server): use VBR for QSV so the max bitrate is respected in https://github.com/immich-app/immich/pull/29240
* fix: ignore external libraries for integrity report checksum check in https://github.com/immich-app/immich/pull/29248
* fix(web): remove map's fullscreen button in https://github.com/immich-app/immich/pull/29192
* refactor: use SemVer classes for version compatability message in https://github.com/immich-app/immich/pull/29056
* fix: sync backfill in https://github.com/immich-app/immich/pull/29267
* fix(mobile): force AssetViewerPage recreation on repeated view intents in https://github.com/immich-app/immich/pull/29235
* fix(mobile): blank notifications page after enabling notifications in https://github.com/immich-app/immich/pull/29232
* fix(mobile): app doesn't exit full-screen mode in https://github.com/immich-app/immich/pull/29301
* fix(mobile): only toggle backup from the switch, not the whole row in https://github.com/immich-app/immich/pull/29236
* fix(mobile): hide video thumbnail when video is ready in https://github.com/immich-app/immich/pull/29012
* fix(mobile): apply exif orientation to android raw photos in https://github.com/immich-app/immich/pull/29337
* fix(server): face region coordinates parsing in https://github.com/immich-app/immich/pull/29333
* feat: honor album access permissions in search endpoints in https://github.com/immich-app/immich/pull/29352
* fix: version compatability check in https://github.com/immich-app/immich/pull/29405
### 📚 Documentation
* fix(docs): instructions on how to use local immich ui in https://github.com/immich-app/immich/pull/27813
* fix(docs): helmet file affected containers in https://github.com/immich-app/immich/pull/27939
* fix(docs): Update Tailscale free tier user and device limits in https://github.com/immich-app/immich/pull/28151
* docs: update rocm installation instructions in https://github.com/immich-app/immich/pull/25434
* fix(docs): document `upgrade-insecure-requests` default in https://github.com/immich-app/immich/pull/28279
* fix(docs): missing colon in config file doc in https://github.com/immich-app/immich/pull/28313
* fix: update server-commands subcommand list in https://github.com/immich-app/immich/pull/28402
* feat(docs): add fixed subnet guide for Synology to prevent firewall issues in https://github.com/immich-app/immich/pull/26554
* chore(docs): update FAQ with profile picture change instructions in https://github.com/immich-app/immich/pull/28634
* chore: update documentation to use mise commands in https://github.com/immich-app/immich/pull/28515
* fix(docs): v3 bumps in https://github.com/immich-app/immich/pull/29007
* docs(server): clarify AssetBulkUploadCheckItem.id is a correlation token in https://github.com/immich-app/immich/pull/29141
* docs(mobile-app): add Play App Signing certificate hash in https://github.com/immich-app/immich/pull/29168
* docs(mobile): point users towards shared setup docs in https://github.com/immich-app/immich/pull/29078
* docs: clarify duplicate exif merging intent in https://github.com/immich-app/immich/pull/29203
* fix(docsc): v3 bump in https://github.com/immich-app/immich/pull/29246
* docs: MS smtp guide in https://github.com/immich-app/immich/pull/29289
### 🌐 Translations
* feat: latest language requests in https://github.com/immich-app/immich/pull/28858
* chore: update translations in https://github.com/immich-app/immich/pull/27764
* feat: languages in https://github.com/immich-app/immich/pull/29088
* chore(web): update translations in https://github.com/immich-app/immich/pull/29036
* chore(web): update translations in https://github.com/immich-app/immich/pull/29162
* fix: turkish readme translation in https://github.com/immich-app/immich/pull/29234
* chore(web): update translations in https://github.com/immich-app/immich/pull/29204
* chore(web): update translations in https://github.com/immich-app/immich/pull/29290
* chore(web): update translations in https://github.com/immich-app/immich/pull/29347
