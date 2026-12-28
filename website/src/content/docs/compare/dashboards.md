---
title: Farranest and start pages
description: Farranest works alongside Homepage, Homarr, Dashy and Heimdall. What each one shows.
---

**Works alongside [Homepage](https://github.com/gethomepage/homepage), [Homarr](https://github.com/homarr-labs/homarr), [Dashy](https://github.com/Lissy93/dashy) and [Heimdall](https://github.com/linuxserver/Heimdall).** They are start pages that you arrange and style as you like, with bookmarks and widgets for your apps. Farranest's Overview page has links to your services too, but it is there to show what is working and what is not.

This page compares against:

- Homepage 2.11.0 (2026-12-22), from its [README](https://github.com/gethomepage/homepage#readme) and [documentation](https://gethomepage.dev).
- Homarr 2.17.1 (2026-12-19), from its [documentation](https://homarr.dev/docs/getting-started/).
- Dashy 4.10.0 (2026-11-22), from its [README](https://github.com/Lissy93/dashy#readme).
- Heimdall 2.8.9 (2026-12-27), from its [README](https://github.com/linuxserver/Heimdall#readme).

The second column names the start pages that document each feature.

| Start page feature | Farranest | Found in | Notes |
|---|---|---|---|
| Links to your services with icons | Yes | All four | You can also upload your own image. |
| Bookmarks to any website | Partial | All four | You can add a service by hand, but there is no separate list of bookmarks. |
| Widgets with data from your apps, such as downloads or media | No | All four | Homepage lists over 100 and Homarr over 80. Heimdall has them for some apps. |
| Free layout of the page | Partial | Homepage, Homarr, Dashy | In Farranest you can reorder and hide the sections of the Overview page. |
| Several pages | No | Dashy | |
| Themes, custom colors or CSS | Partial | Homepage, Dashy | Farranest has a light and a dark theme only. |
| Web search box | No | Homepage, Dashy, Heimdall | Farranest's search only finds things inside Farranest. |
| Weather | Yes | Homepage | |
| Status of each service | Yes | Homepage, Dashy | Farranest adds history, retries and alerts. |
| Docker container status | Yes | Homepage, Homarr | |
| Services found through Docker labels | Yes | Homepage | Farranest also finds containers without labels and asks before it adds them. |
| Kubernetes | No | Homepage | |
| Set up in the browser | Yes | Homarr, Dashy, Heimdall | |
| Set up in YAML files | Partial | Homepage, Dashy | Only for [some of the settings](../../configuration-as-code/). |
| Several users | Yes | Homarr, Dashy, Heimdall | |
| Sign-in with OIDC | Yes | Homepage, Homarr, Dashy | |
| Sign-in with LDAP | No | Homarr | |
| Install as an app on the phone (PWA) | Yes | Dashy | |
| 20 or more languages | No | Homepage, Dashy, Heimdall | English and Spanish. |

## When to pick a start page

- **Homepage** if you like to keep the configuration in YAML and want data from many apps on one page.
- **Homarr** if you want to build the page by dragging, without files, and share them with users and groups.
- **Dashy** if you want to control the look in detail, or need several pages.
- **Heimdall** if you want a simple page of links that takes a few minutes to set up.

If a good-looking page with links is all you need, any of them is a better choice than Farranest, and lighter to maintain.

## Using both

Keep your start page as the browser's home page, and add a link to Farranest. Use Farranest for alerts, history, machines, updates and backups. You can turn off the status checks of the start page, because Farranest already does them.

Homepage and Dashy need no sign-in by default. Set one up, or keep them inside your network.
