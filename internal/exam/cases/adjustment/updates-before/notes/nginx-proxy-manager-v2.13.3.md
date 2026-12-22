<p>
  <img src="https://img.shields.io/badge/openresty-1.27.1.2-00DED7.svg?style=for-the-badge">
  <img src="https://img.shields.io/badge/certbot-5.1.0-00C6DE.svg?style=for-the-badge">
  <img src="https://img.shields.io/badge/s6overlay-3.2.1.0-00A8DE.svg?style=for-the-badge">
</p>

## Changes

- Fix redirection hosts scheme option mismatching
- Adds missing redirection hosts http code option
- Update _access.conf to fix access_list.pass_auth logic
- Add MC-HOST24 DNS plugin
- Bump certbot-dns-leaseweb to 1.0.3
- Fix initial setup user bug
- Fix hamburger menu on mobile

## Upgrade path notes:
This adds a migration file, so please backup your database and /data mountpoint prior to upgrading.

You will not be able to _easily_ go back to an earlier version after this migration is applied!

## Docker images

- [jc21/nginx-proxy-manager:latest](https://hub.docker.com/layers/jc21/nginx-proxy-manager/latest/images/sha256-407122cc88bddcf93a07dfc780d93fc7edd5955270e03edab4e6f6ace172bbae)
- [jc21/nginx-proxy-manager:2](https://hub.docker.com/layers/jc21/nginx-proxy-manager/2/images/sha256-407122cc88bddcf93a07dfc780d93fc7edd5955270e03edab4e6f6ace172bbae)
- [jc21/nginx-proxy-manager:2.13.3](https://hub.docker.com/layers/jc21/nginx-proxy-manager/2.13.3/images/sha256-407122cc88bddcf93a07dfc780d93fc7edd5955270e03edab4e6f6ace172bbae)
