---
title: Homelab map
description: Diagrams of your homelab drawn from what Farranest knows, by rules or with an AI model, served by an optional container with no network.
---

*Infrastructure → Map* shows diagrams of your homelab, drawn with [archify](https://github.com/tt-a1i/archify) (Apache-2.0). They come only from facts Farranest has collected: machines, containers, services with open ports, networks and reverse proxy routes.

- **Overview**: the internet, the router, the devices on your LAN, each machine with its apps grouped by compose project, and the reverse proxy. A guided story walks through it from the internet inwards.
- **One diagram per machine**: its containers by compose project, native services with their open ports, routes, VPN and dependency links.

There are at most 10 diagrams. The overview links to each machine and each machine links back, so you can drill down and return.

Statuses, metrics and timestamps are not drawn: they change all day. *Infrastructure → Machines* and *Network* show those.

## Unconfirmed

Anything Farranest only deduced, and routes whose destination it could not find, go to a card called **Unconfirmed**. They are never drawn as facts. The card lists up to five and says how many more there are.

## Turn it on

Drawing needs Node and Chromium, which the hub image does not carry. They live in an optional container, `farranest-archify`, in the compose profile `map`:

```sh
docker compose --profile map up -d
```

Until it runs, the page says so and explains how to start it. The container has no network (`network_mode: none`), drops all capabilities, has a read-only root filesystem and runs as user 65532. It talks to the hub over a Unix socket in a volume that only the two containers mount, set by `FARRANEST_ARCHIFY_SOCKET` (see [Configuration](../configuration/)). It holds no model, no AI tool and no credentials.

## On Overview

The **homelab map** section of Overview sums the map up: each machine with its status, how many containers, native services and services it runs, its apps grouped by compose project as on its diagram, and anything that is down. It comes from the same facts as the diagrams, so it works without the `farranest-archify` container and without AI. The machine's name opens its diagram. Show, hide or move it with *Arrange*; it replaces the «Where things live» section of earlier versions, and a saved layout keeps its place and visibility.

## Without AI

The hub lays the diagrams out by rules: one overview and one diagram per machine that runs something, with positions computed in code. The result is the same every time for the same facts. The diagram text follows *Settings → General → Language*.

## With AI

Connect a model to the **Diagrams agent** in *Automation → Pilot* (see [Optional AI](../ai/)). Any provider works: an OpenAI-compatible server, Anthropic, or the Claude Code binary you bring. The agent starts from the diagrams in force and improves and maintains them. The hub then runs archify's own workflow around what the model returns:

1. **Finalize**: archify validates the diagram, builds the page and checks it in a real browser.
2. **Repair**: if archify refuses it, the model gets archify's diagnostics and tries again, up to two times.
3. **Visual review**: the model looks at light and dark screenshots. Providers that refuse images review from archify's text signals instead.
4. **Placement round**: one round of new positions, kept only if it does not add line crossings.
5. **Coverage check**: every app in the facts must be visible in some node's label, sublabel or tag. If one is missing the model gets one more pass with the exact list. If it still misses, nothing from that run is kept and the previous diagrams stay.

The page shows when each diagram was generated, whether by rules or by which model, and the tokens of the last AI run.

The prompts are large. Small local models may fail to produce valid diagrams, and the visual review needs a model that accepts images. When the AI fails or is off, the rule-based diagrams stay. The agent has a monthly token budget like the others.

## When it redraws

The hub checks the facts every minute. After a change has been stable for 10 minutes, it redraws only the diagrams that change affects. AI passes run automatically at most every 6 hours. With no change, nothing is redrawn and the model is not called. Statuses and versions do not count as changes.

**Regenerate now** (admins) lets you choose the scope: what changed, this diagram, or all. You can also add instructions for the AI, up to 1500 characters, such as "group the media apps together". They reach the model as your request, separate from the facts.

## Privacy and security

- Names and labels of containers, devices and hosts are untrusted. The hub cleans them (one line, no control characters, bounded length), sends them to the model inside `<<<untrusted_data …>>>` markers, and archify escapes them when it draws.
- The model's answer is validated before anything is drawn: type, names, placement, references, size, and links only to diagrams that exist. A run may change only the diagrams it was asked to make editable.
- Each page is served at `/api/v1/map/t/<token>/<name>.html` inside a sandboxed frame. The response has `Content-Security-Policy: sandbox allow-scripts allow-downloads` without `allow-same-origin`, so the page has an opaque origin and cannot read your session cookie, local storage or the API. It also sets `default-src 'none'`, `connect-src 'none'` and `frame-ancestors 'self'`. The page loads nothing from the internet.
- The token is an HMAC-signed, scoped token valid for 4 hours and bound to your session: signing out ends it.
- With a hosted model, the facts and your instructions leave your network, as with any [agent](../ai/#what-data-leaves-your-network). With a model at home they do not. Environment variable values are not part of the facts beyond `scheme://host:port` for variables that name another host.

The [threat model](https://github.com/Farravid/farranest/blob/main/docs/threat-model.md) lists the accepted risks, among them that Chromium runs with `--no-sandbox` inside a container that has no network and no capabilities.

## archify: version and license

The container pins archify by version and sha256, so a build always draws with the release it was tested with. To update, run `scripts/update-archify.sh <version>` in the repository: it changes the version and checksum in the Dockerfile and refreshes the copies of archify's `LICENSE` and `NOTICE` in `third_party/archify/`. Then rebuild the image.

archify is licensed under Apache-2.0, by its authors, and is not part of the hub image.
