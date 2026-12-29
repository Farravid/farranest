# Service logos

Copied from [homarr-labs/dashboard-icons](https://github.com/homarr-labs/dashboard-icons) (`svg/` and `png/`), Apache 2.0 license. Farranest serves them from here: the browser fetches nothing from outside.

`samba` is their `samba-server`. `questarr` is resized, and `questarr-dark` is the same image with its navy lightened for the dark theme.

The names and logos are trademarks of their owners. They are here only to recognise each service and imply no endorsement.

Before copying them, every SVG was checked for `<script>`, `foreignObject`, external links and `on*` handlers. The ones added later (`tailscale`, `ntfy`, `proton-vpn`, `proton-drive`, `google-drive`, `matter`) passed the same check: they carry at most a `<style>` of classes, no scripts or links.

These come from the projects themselves, because dashboard-icons doesn't have them or has no square version. They passed the same check:

- `aurral`: [lklynet/aurral](https://github.com/lklynet/aurral) (`frontend/public/favicon.svg`), MIT.
- `clamav`: [Cisco-Talos/clamav](https://github.com/Cisco-Talos/clamav) (`logo.png`), GPL-2.0.
- `excalidash` and `excalidash-dark`: [ZimengXiong/ExcaliDash](https://github.com/ZimengXiong/ExcaliDash) (`frontend/public/favicon-light.svg` and `favicon-dark.svg`), LGPL-3.0.
- `hindsight`: [hindsightai/hindsight](https://github.com/hindsightai/hindsight) (`hindsight-control-plane/public/favicon.png`), MIT. dashboard-icons only has the wide logo with the name.
- `holyarrs`: [holyarrs/holyarrs](https://github.com/holyarrs/holyarrs) (`app/frontend/static/brand/favicon.svg`), AGPL-3.0.
- `immich-places`: [Majorfi/immich-places](https://github.com/Majorfi/immich-places) (`public/logo.svg`), MIT.
- `mcphub`: [samanhappy/mcphub](https://github.com/samanhappy/mcphub) (`frontend/favicon.ico`, its 32x32 image; there is no larger one), Apache 2.0. `docs/favicon.svg` in that repository is the logo of the Mintlify docs template, not MCPHub's.
- `paseo`: [getpaseo/paseo](https://github.com/getpaseo/paseo) (`packages/website/public/logo.svg`), its white stroke turned black, Apache 2.0.
- `sharp-search` and `sharp-search-dark`: the mark in [Belluxx/sharp-search](https://github.com/Belluxx/sharp-search) (`docs/banner.svg`), cropped, one file per theme, MIT.
- `slskd`: [slskd/slskd](https://github.com/slskd/slskd) (`etc/icon.svg`), AGPL-3.0.
- `tunet`: [oyvhov/Tunet](https://github.com/oyvhov/Tunet) (`public/favicon.svg`), GPL-3.0.

`farranest` and `farranest-dark` are Farranest's own mark (`public/icon.svg`), one file per theme.

To add one, copy the file here and add its entry in `src/lib/logos.ts`.
