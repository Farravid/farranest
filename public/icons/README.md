# Service logos

Copied from [homarr-labs/dashboard-icons](https://github.com/homarr-labs/dashboard-icons) (`svg/` and `png/`), Apache 2.0 license. Farranest serves them from here: the browser fetches nothing from outside.

The names and logos are trademarks of their owners. They are here only to recognise each service and imply no endorsement.

Before copying them, every SVG was checked for `<script>`, `foreignObject`, external links and `on*` handlers. `clamav-security` was left out: the SVG weighed 340 KB because of an embedded image and the PNG was empty. The ones added later (`tailscale`, `ntfy`, `proton-vpn`, `proton-drive`, `google-drive`) passed the same check: they only carry a `<style>` of classes, no scripts or links.

`farranest` and `farranest-dark` are Farranest's own mark (`public/icon.svg`), one file per theme.

To add one, copy the file here and add its entry in `src/lib/logos.ts`.
