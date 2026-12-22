# v4.0.0

Welcome to Immich `v4.0.0`!

At the end of the year, we're back with one last major version: `v4.0.0`! 🎉 Not only that, FUTO Backups has also entered its public beta, and you'll find it in Immich `v4.0.0`. Please give it a try and let us know how it goes and where we can improve (we are exceedingly good at hearing and acting on feedback)! For support, please join the Immich Discord and head to [#backups-general](https://discord.gg/JtcrRtMQT). 

We wish everyone a great holiday season and to those who celebrate: have a nice Christmas! The Immich team is also going to slow down with development now. Expect us to be back with even more energy in the new year!

## Breaking changes

This release includes several breaking changes; read the full migration guide [here](https://immich.app/blog/v4-migration). Notably, there is now an easy migration path to newer Postgres versions. We encourage people to update to pg19. 

For the default install using our docker-compose file, it is as simple as replacing the Postgres image: 

```diff
[...]

  database:
    container_name: immich_postgres
-   image: ghcr.io/immich-app/postgres:14-vectorchord0.4.3-pgvectors0.2.0@sha256:bcf63357191b76a916ae5eb93464d65c07511da41e3bf7a8416db519b40b1c23
+   image: ghcr.io/immich-app/postgres:19-vectorchord1.5.0-upgrade
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_USER: ${DB_USERNAME}
      POSTGRES_DB: ${DB_DATABASE_NAME}
      POSTGRES_INITDB_ARGS: '--data-checksums'
      # Uncomment the DB_STORAGE_TYPE: 'HDD' var if your database isn't stored on SSDs
      # DB_STORAGE_TYPE: 'HDD'
    volumes:
[...]
```

Further, we also recommend mounting `/cache` inside the Immich server container now:

```diff
  immich-server:
    container_name: immich_server
    image: ghcr.io/immich-app/immich-server:${IMMICH_VERSION:-release}
    # extends:
    #   file: hwaccel.transcoding.yml
    #   service: cpu # set to one of [nvenc, quicksync, rkmpp, vaapi, vaapi-wsl] for accelerated transcoding
    volumes:
      # Do not edit the next line. If you want to change the media storage location on your system, edit the value of UPLOAD_LOCATION in the .env file
      - ${UPLOAD_LOCATION}:/data
+     # change the left side to wherever the cache data should be stored
+     - ./cache:/cache
      - /etc/localtime:/etc/localtime:ro
      
[...]
```

For more details refer to the [migration guide](https://immich.app/blog/v4-migration).

## How to update

First, update the `IMMICH_VERSION` in your `.env` file to `v4`:

```diff
- IMMICH_VERSION=v3
+ IMMICH_VERSION=v4
```

Then run the usual update commands:

```bash
docker compose pull && docker compose up -d
```


## Highlights

* FUTO Backups
* Passkeys
* Notifications with Apprise
* System config as environment variables
* HDR preview images
* Bulk updating tags (web)
* Security and performance improvements


### FUTO Backups

FUTO Backups is our extremely simple cloud backup solution for Immich. It is integrated in Immich v4 so you can start using it right now. If you don't have proper backups, or even if you do, we would love for you to try it out and give us feedback. It is currently free, but will be transitioning to a paid product early next year (mid-to-late January), pricing is $3/month minimum, with 500GB included, then $6.50/TB if you exceed the included 500GB. Earliest paid transition date is January 15th but we might delay until end of January, depending on how things go.

Between now and then, you’ll be able to use FUTO Backups fully for free on all platforms (Immich, Standalone, Mac, Windows). When we do get to the “billing start date”, we’ll start collecting usage every day and bill you at the end of the period, or at the end of a subsequent period if you have not reached our minimum billing threshold, which is $9.

Right now, FUTO Backups only supports backing up to FUTO “Cloud”, but we’ll add support for backing up to any standard S3 provider *before* we transition to a fully paid product, with buddy backups planned soon afterwards. Using FUTO Backups with your own S3 will be completely free, which is in line with FUTO not wanting to lock anyone into any one platform.

It’s been an absolutely massive amount of work to get here. We want to one of our beta testers that have been flagging issues for us for months now. Over the holidays, the Backups team will slow down and our incident response for anything not security related will be best-effort, as it’s our last holiday season without paying customers, and as such, on-call.

Again, you can reach out to us on discord in the [#backups-general](https://discord.gg/JtcrRtMQT) channel.

### Passkeys

Immich now has passkeys support. Create a passkey under User Settings => Passkeys and use it to login. Similar to password login and OAuth login, passkeys can be turned on or off in admin settings.

<img width="1207" height="492" alt="User passkey settings with a Bitwarden passkey entry" src="https://github.com/user-attachments/assets/6b409eb6-8fff-4643-9030-c5c01d94dc56" />
<img width="1809" height="997" alt="Immich login page with a new _Login with passkey_ button" src="https://github.com/user-attachments/assets/30eb349d-c30b-4907-a868-35703a503138" />


### Apprise notifications

In addition to email, Immich now supports sending notifications via [Apprise](https://github.com/caronc/apprise). This lets users receive notifications through *over 200* services, such as Signal, ntfy, Discord, Telegram, and many more. Similar to Email, notifications for events such as being invited to an album can be individually toggled. After an administrator set up the connection to the Apprise API server, users can configure URLs for services they want to receive notifications through. This can easily be done with [Apprise's URL builder](https://appriseit.com/url-builder/).

<img width="1280" height="720" alt="User notification Apprise settings showing two URLs being configured  Their content is hidden" src="https://github.com/user-attachments/assets/f0b36d11-6415-477e-ba33-b72ab44092d0" />

Additionally, users may also choose tags that are available on the Apprise API server from a dropdown for quick access. Those need to be configured by an administrator in Apprise beforehand.

<img width="1280" height="720" alt="User notification Apprise settings showing an open dropdown with the tags available on the Apprise server" src="https://github.com/user-attachments/assets/6093b975-7dbf-4a96-9205-7a02308c3263" />

### System config improvements: env support!

Every system config setting can now be set through a corresponding environment variable. All system config environment variables are prefixed with `IMMICH_CONFIG_`, followed by the path to the setting in `UPPER_SNAKE_CASE`. For instance, the password for an Apprise server can be set with `IMMICH_CONFIG_NOTIFICATIONS_APPRISE_PASSWORD`. This is particularly helpful for passing secrets to Immich.

Further, using a JSON config file does not fully disable the admin settings in the web interface anymore. Only the fields that are actually set in either the config file or through an env variable will become read-only in the web interface. The priority hereby is always `env > config file > web UI`.

<img width="890" height="163" alt="Apprise password field is disabled and shows a disclaimer that it has been set through the environment variable" src="https://github.com/user-attachments/assets/44bd7eba-ee3d-420f-baf4-d0bb38704e57" />

### HDR preview images

A long-requested feature, the server can now generate HDR images when the target format is JPEG or JPEG XL and the original is a compatible HDR image. This needed a proper HDR pipeline that went beyond the capabilities of our existing processing, so we revamped our image processing as part of this, collaborating with libvips to make this possible.

<img width="1622" height="1080" alt="A cat watches over a sunlit garden with dappled shadows, potted flowers and mossy cobblestones  The image will render as HDR or SDR depending on where you view it" src="https://github.com/user-attachments/assets/ef38e6bf-e514-4042-aeb0-762553153dec" />

For the generated images to be HDR, the original image must be either native HDR (with CICP metadata), Ultra HDR JPEG, or a RAW image format. Developing previews for RAW images required a new algorithm for auto-exposure and other color processing, so RAW images will likely look different (and hopefully better!) than before.

To take advantage of these changes, you can go to the [Image Settings](https://my.immich.app/admin/system-settings?isOpen=image+preview-settings) and ensure the target format is JPEG or JPEG XL for the sizes you’d like to be HDR. Note that JPEG XL outputs support HDR natively, so they will be smaller than JPEG images as they don’t need a gain map. If your browser clients are all new enough to use JPEG XL, we recommend using it as the target format.

#### Caveats

* The mobile app does not render images in HDR just yet, though the web app does
* JXL and HEIF images with gain maps (e.g. HEIFs from iPhones) won’t be recognised as HDR, so the outputs will be SDR for these images
* Targeting WebP will always output SDR

We intend to address these limitations in later updates.

### Bulk updating tags (web)

On web it is now possible to edit tags of multiple assets at once. While browsing the timeline, multiple assets can be selected, and get added/removed tags. 

<img width="1165" height="624" alt="Multiple assets are selected, a menu with the option _Add_Edit tags_ highlighted is open" src="https://github.com/user-attachments/assets/bf853ffe-28f4-4793-9f4a-1567fa08bc85" />

## Better library scanning

This release includes some significant work on external library scanning. Here is a fancy graph showing before and after results:

<img width="1692" height="778" alt="A chart showing a 12.9x performance increase with 1M assets, 14.1x with 5M assets, and 10M cannot even be scanned on v3.4.2" src="https://github.com/user-attachments/assets/4fea9209-c09c-4a8e-a567-067982ea86cd" />


When re-scanning a library without any changes, we measured an up to 14x performance increase while also lowering memory requirements significantly. In short, we wrote a custom, Rust based file walking implementation tailored and optimized for Immich use cases. It has better memory management with back pressure, multi-threading, improved error handling, and streaming. The in-house implementation is published to NPM as `@immich/walkrs`  and the source code is available on GitHub at <https://github.com/immich-app/walkrs>. Please let us know if you use external libraries and if you notice any improvement, issues, or other problems with scanning.


## Postgres 19

As many of you probably already heard at this point, PostgreSQL 14 has reached its end of life. Immich's recommended version has been pg14 ever since it started, so most instances out there are on a now-outdated version of postgres. `v4.0.0` changes the default to PostgreSQL 19 and includes a migrator image for easy upgrades. See the [Migration Guide](https://immich.app/blog/v4-migration) for more information.


## What's Changed

### 🚨 Breaking Changes

* fix!: strict birthdate validation in <https://github.com/immich-app/immich/pull/33250>
* fix(server): default shared links to not allow uploads in <https://github.com/immich-app/immich/pull/32622>
* fix(server): mark jobs as failed when handler throws (#32815) in <https://github.com/immich-app/immich/pull/32860>
* feat!: nullable empty string fields in <https://github.com/immich-app/immich/pull/33520>
* chore(server)!: remove deprecated items in <https://github.com/immich-app/immich/pull/33591>
* fix(server)!: only accept form bodies on endpoints that need them in <https://github.com/immich-app/immich/pull/33705>
* feat(server)!: layered config sources in <https://github.com/immich-app/immich/pull/33633>
* chore!: make PATCH the default in the sdk for updateAdminConfig in <https://github.com/immich-app/immich/pull/33780>
* feat(server)!: enable helmet by default in <https://github.com/immich-app/immich/pull/33837>
* chore(ml)!: make v2 models default in <https://github.com/immich-app/immich/pull/33838>
* chore!: remove "me" album user shortcut in <https://github.com/immich-app/immich/pull/33874>
* chore!: remove deprecated deviceId and deviceAssetId in <https://github.com/immich-app/immich/pull/33871>
* fix(server)!: reject empty passwords in <https://github.com/immich-app/immich/pull/33870>
* fix: trim activity comments in <https://github.com/immich-app/immich/pull/33973>
* chore!: remove backups feature flag in <https://github.com/immich-app/immich/pull/33927>
* feat(server)!: remove albums and facets from search response in <https://github.com/immich-app/immich/pull/33936>
* feat(server): return a documented view of validation errors in <https://github.com/immich-app/immich/pull/34036>
* chore: mount cache dir in <https://github.com/immich-app/immich/pull/34194>
* chore(server)!: raise vchord minimum in <https://github.com/immich-app/immich/pull/34271>

### 🔒 Security

* fix(server): reject cross-origin requests that use the session cookie in <https://github.com/immich-app/immich/pull/33288>
* fix(server): redact credentials in request logs in <https://github.com/immich-app/immich/pull/33682>

### 🚀 Features

* feat(mobile): login with passkey in <https://github.com/immich-app/immich/pull/32782>
* feat(mobile): avif decoder in <https://github.com/immich-app/immich/pull/32809>
* feat: filter by GPS coordinates in geolocation utility in <https://github.com/immich-app/immich/pull/22227>
* feat(server): use libvips directly for HDR previews in <https://github.com/immich-app/immich/pull/33735>
* feat(server): ultra hdr images in <https://github.com/immich-app/immich/pull/33757>
* feat(server): config environment variables in <https://github.com/immich-app/immich/pull/33636>
* feat: per-setting config locks in <https://github.com/immich-app/immich/pull/33640>
* feat(web): tag bulk update in <https://github.com/immich-app/immich/pull/28570>
* feat(server): run futo backups across multiple api workers in <https://github.com/immich-app/immich/pull/33820>
* feat: hdr previews for camera raws in <https://github.com/immich-app/immich/pull/33810>
* feat: support pinning albums to top of list in <https://github.com/immich-app/immich/pull/30893>
* feat: Apprise notifications in <https://github.com/immich-app/immich/pull/32605>
* feat: unhide FUTO Backups in <https://github.com/immich-app/immich/pull/33864>
* feat(server): resumable uploads in <https://github.com/immich-app/immich/pull/22385>
* feat(backups): futo backups 1.36.0 in <https://github.com/immich-app/immich/pull/34134>
* feat(backups): futo backups 1.39.1 in <https://github.com/immich-app/immich/pull/34175>

### 🌟 Enhancements

* feat(mobile): passkeys page with new passkey in <https://github.com/immich-app/immich/pull/32781>
* feat(mobile): list passkeys in <https://github.com/immich-app/immich/pull/32783>
* feat(mobile): rename passkeys in <https://github.com/immich-app/immich/pull/32784>
* feat(mobile): delete passkeys in <https://github.com/immich-app/immich/pull/32785>
* feat(server): count finished jobs per queue in telemetry in <https://github.com/immich-app/immich/pull/33025>
* feat(server): thumbnail effort in <https://github.com/immich-app/immich/pull/33335>
* feat: workflow tag filter children matching in <https://github.com/immich-app/immich/pull/33213>
* perf(mobile): leaner thumbnail tiles in <https://github.com/immich-app/immich/pull/33378>
* feat: add 360p thumbnail resolution in <https://github.com/immich-app/immich/pull/33376>
* fix(server): preserve library filenames in downloads in <https://github.com/immich-app/immich/pull/32853>
* chore(mobile): remove swipe to delete album in <https://github.com/immich-app/immich/pull/33581>
* perf(server): scan libraries with walkrs in <https://github.com/immich-app/immich/pull/33527>
* feat(web): add none rating search in <https://github.com/immich-app/immich/pull/33594>
* feat(mobile): passkeys through the server's web page in <https://github.com/immich-app/immich/pull/33453>
* feat(server): per-property config locks in <https://github.com/immich-app/immich/pull/33634>
* feat(ui): show personal storage usage for unlimited quotas in <https://github.com/immich-app/immich/pull/31888>
* feat(server): keyset cursor pagination in <https://github.com/immich-app/immich/pull/32458>
* feat(server): change default to `ViT-B-16-SigLIP2__webli` for new instances in <https://github.com/immich-app/immich/pull/33842>
* feat(server): memory-efficient vector indexing in <https://github.com/immich-app/immich/pull/33836>
* feat(server): setup complete flag in <https://github.com/immich-app/immich/pull/33923>
* feat: Convert buttons calling goto to links in <https://github.com/immich-app/immich/pull/33803>

### 🐛 Bug fixes

* fix(server): convert to nv12 before hwupload for VAAPI with software decoding in <https://github.com/immich-app/immich/pull/32474>
* fix(mobile): use the same album sort labels as web in <https://github.com/immich-app/immich/pull/32822>
* fix(mobile): show view in timeline for photos opened from a deep link in <https://github.com/immich-app/immich/pull/33001>
* fix(mobile): clear the app's cookies on logout in <https://github.com/immich-app/immich/pull/32965>
* fix(mobile): delete leftover share files when the app starts in <https://github.com/immich-app/immich/pull/32989>
* fix(mobile): prevent spam taps in memories viewer in <https://github.com/immich-app/immich/pull/32869>
* fix(mobile): show memories right after the first login in <https://github.com/immich-app/immich/pull/33030>
* fix(web): search for unknown city in <https://github.com/immich-app/immich/pull/33047>
* fix(web): tag navigation from a missing path in <https://github.com/immich-app/immich/pull/33052>
* fix(mobile): ignore taps on a button while its action runs in <https://github.com/immich-app/immich/pull/33029>
* fix(mobile): handle links to locked and trashed photos in <https://github.com/immich-app/immich/pull/33034>
* fix(mobile): keep the store cache in sync with the db in <https://github.com/immich-app/immich/pull/32966>
* fix(mobile): align memory ordering with server in <https://github.com/immich-app/immich/pull/33060>
* fix(mobile): don't cache error and redirect answers on android in <https://github.com/immich-app/immich/pull/33107>
* fix(mobile): don't crash on relative redirects on android in <https://github.com/immich-app/immich/pull/33196>
* fix(mobile): scroll timeline to the closed photo in <https://github.com/immich-app/immich/pull/33158>
* fix(server): sync transaction isolation in <https://github.com/immich-app/immich/pull/32820>
* fix(server): respect thumbnail settings for face thumbnails in <https://github.com/immich-app/immich/pull/33333>
* fix(web): setting input label in <https://github.com/immich-app/immich/pull/33365>
* fix(server): remove upgrade-insecure-requests from csp in <https://github.com/immich-app/immich/pull/33276>
* fix(web): load email template preview from the server in <https://github.com/immich-app/immich/pull/33344>
* fix: render storage template previews on the server in <https://github.com/immich-app/immich/pull/33282>
* fix(web): people thumbnail refresh in <https://github.com/immich-app/immich/pull/33361>
* fix(web): person merge suggestion name in <https://github.com/immich-app/immich/pull/33368>
* fix(mobile): add background uploads to synced albums in <https://github.com/immich-app/immich/pull/33162>
* fix(server): remove includeSubDomains from hsts in <https://github.com/immich-app/immich/pull/33279>
* fix(mobile): keep assets selected after upload in <https://github.com/immich-app/immich/pull/33242>
* fix(web): pass locale to heatmap start date for weekday alignment in <https://github.com/immich-app/immich/pull/33324>
* fix(mobile): keep the newest logs when trimming the app log in <https://github.com/immich-app/immich/pull/33489>
* fix(mobile): handle server url redirects on login in <https://github.com/immich-app/immich/pull/33477>
* fix(server): remux fragmented mp4 in <https://github.com/immich-app/immich/pull/33502>
* fix(server): keep source timestamps when transcoding VFR video in <https://github.com/immich-app/immich/pull/31407>
* fix(mobile): skip files the server doesn't accept in backup in <https://github.com/immich-app/immich/pull/33320>
* fix(mobile): preload only the preview of big neighbor photos in <https://github.com/immich-app/immich/pull/33481>
* fix(mobile): skip original load when local preview is already full size in <https://github.com/immich-app/immich/pull/33513>
* fix(web): keep video settings menu above the controls in <https://github.com/immich-app/immich/pull/33544>
* fix(web): reveal the timeline before focusing the jumped-to asset in <https://github.com/immich-app/immich/pull/33543>
* fix(web): ignore timeline top section height while the viewer is open in <https://github.com/immich-app/immich/pull/33542>
* fix(web): force focus-visible when jumping to a timeline asset in <https://github.com/immich-app/immich/pull/33541>
* fix(mobile): dispose image frames in the photo view in <https://github.com/immich-app/immich/pull/33584>
* fix(mobile): birthday memory lane order in <https://github.com/immich-app/immich/pull/33580>
* fix: add reset sync for mobile OCR reset in <https://github.com/immich-app/immich/pull/32812>
* fix(mobile): better scrubber position on iPhone Duo in <https://github.com/immich-app/immich/pull/33598>
* fix(server): don't use raw sensor data as embedded preview in <https://github.com/immich-app/immich/pull/31831>
* fix(web): allow decimals in workflow number fields without a precision in <https://github.com/immich-app/immich/pull/33588>
* fix(web): Show the confirmation dialog when closing the editor with the Escape key if there are unsaved changes in <https://github.com/immich-app/immich/pull/33299>
* fix(server): cross-origin media embeds with helmet enabled in <https://github.com/immich-app/immich/pull/33718>
* fix(mobile): use the picked date for time zone offsets in <https://github.com/immich-app/immich/pull/33596>
* fix(web): remove the Chrome HDR seam workaround in <https://github.com/immich-app/immich/pull/33736>
* fix(server): apply editor rotate/mirror edits to person thumbnails in <https://github.com/immich-app/immich/pull/33270>
* fix(web): crop favicon to match the old behavior in <https://github.com/immich-app/immich/pull/33467>
* fix(mobile): keep the glide after a pan when animations are disabled in <https://github.com/immich-app/immich/pull/33768>
* fix(server): face detection on edited previews in <https://github.com/immich-app/immich/pull/33778>
* fix(server): order edits by sequence in <https://github.com/immich-app/immich/pull/33776>
* fix(mobile): bool selects in generated translations in <https://github.com/immich-app/immich/pull/33770>
* fix(mobile): decode big originals one at a time on iOS in <https://github.com/immich-app/immich/pull/33775>
* fix(mobile): memory card image decode size in <https://github.com/immich-app/immich/pull/33506>
* fix(web): Fix trackpad zoom/pinch speed in <https://github.com/immich-app/immich/pull/33456>
* fix(ml): fetch onnxruntime source from intel's fork in <https://github.com/immich-app/immich/pull/33832>
* fix(web): allow selecting OCR text under toolbar in <https://github.com/immich-app/immich/pull/33468>
* fix(web): show video control tooltips above the activity buttons in <https://github.com/immich-app/immich/pull/33545>
* fix(web): workflow layout on small screens in <https://github.com/immich-app/immich/pull/33564>
* fix(web): workflow json editor styles with csp in <https://github.com/immich-app/immich/pull/33353>
* fix(server): widen video timestamps and bitrates to bigint in <https://github.com/immich-app/immich/pull/33786>
* fix(server): add onConflict method to embeddings insertion in <https://github.com/immich-app/immich/pull/33834>
* fix(mobile): wait for the frame before the next big decode in <https://github.com/immich-app/immich/pull/33830>
* fix(server): use decoder for raw image dimensions in <https://github.com/immich-app/immich/pull/33839>
* fix(web): hide the progress bar stop dot in <https://github.com/immich-app/immich/pull/33866>
* fix: enum schema check in <https://github.com/immich-app/immich/pull/33917>
* fix: trim shared link slug in <https://github.com/immich-app/immich/pull/33970>
* fix(web): timeline stops loading after switching person in <https://github.com/immich-app/immich/pull/33984>
* fix(web): cancel timeline init on destroy in <https://github.com/immich-app/immich/pull/33985>
* fix(web): fill the search input when going back from a person's page in <https://github.com/immich-app/immich/pull/33934>
* fix(mobile): drop big originals from the image cache in <https://github.com/immich-app/immich/pull/33865>
* fix: properly load prerelease server version in <https://github.com/immich-app/immich/pull/33998>
* fix(server): valid openapi spec in <https://github.com/immich-app/immich/pull/34012>
* fix(server): persist video timebase numerator in <https://github.com/immich-app/immich/pull/33840>
* fix(mobile): decode big local originals one at a time on iOS in <https://github.com/immich-app/immich/pull/33981>
* fix(server): limit webp full-size images to 16383 px in <https://github.com/immich-app/immich/pull/34009>
* fix: upgrade to exiftool 13.69 in <https://github.com/immich-app/immich/pull/34152>
* fix(mobile): rebuild the timeline when its service changes in <https://github.com/immich-app/immich/pull/34153>
* fix(server): remove asset.replace from api keys in <https://github.com/immich-app/immich/pull/34155>
* fix(server): remove empty upload files in <https://github.com/immich-app/immich/pull/34160>
* fix(server): workflow number field precision in <https://github.com/immich-app/immich/pull/34156>
* fix(server): trash assets removed while watching in <https://github.com/immich-app/immich/pull/34164>
* fix(web): panorama initial heading in <https://github.com/immich-app/immich/pull/34167>
* fix(web): skip unsaved changes prompt after deleting a workflow in <https://github.com/immich-app/immich/pull/34171>
* fix(web): timeline unclickable after closing viewer in <https://github.com/immich-app/immich/pull/34168>
* fix(server): show smtp verify error in <https://github.com/immich-app/immich/pull/34174>
* fix(server): crop edited raw thumbnails at full size in <https://github.com/immich-app/immich/pull/34181>
* fix(server): skip merging duplicate group into itself in <https://github.com/immich-app/immich/pull/34182>
* fix(server): restore owner rewrite for longer role names in <https://github.com/immich-app/immich/pull/34192>

### 📚 Documentation

* docs: render the README logo as a non-clickable image in <https://github.com/immich-app/immich/pull/33547>
* fix(docs): various fixes in <https://github.com/immich-app/immich/pull/33312>
* fix(docs): sentence case headings, typos and name capitalization in <https://github.com/immich-app/immich/pull/33700>
* docs: csp note for custom map styles in <https://github.com/immich-app/immich/pull/33413>
* docs: note on restricting the published port behind a reverse proxy in <https://github.com/immich-app/immich/pull/33540>
* docs: layered config in <https://github.com/immich-app/immich/pull/33645>
* docs: correct pin code digit count in <https://github.com/immich-app/immich/pull/33966>
* docs(server): document uploads api in <https://github.com/immich-app/immich/pull/34067>
* chore(server): bump pgvector to v1 in <https://github.com/immich-app/immich/pull/34007>
* docs: document cache directory in <https://github.com/immich-app/immich/pull/34196>

### 🌐 Translations

* chore(web): update translations in <https://github.com/immich-app/immich/pull/33351>
* chore(web): update translations in <https://github.com/immich-app/immich/pull/33357>
