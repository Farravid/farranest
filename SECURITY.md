# Security policy

## Reporting a vulnerability

Do not open a public issue, discussion or pull request for a security problem.

Open a private security advisory: on GitHub, go to the repository's **Security** tab and choose **Report a vulnerability**, or use <https://github.com/Farravid/farranest/security/advisories/new>. This keeps the report visible only to the maintainer until a fix is ready.

<!-- Private reporting needs a public repository. Until then there is no
     other channel; the advisory form is the only way. -->

Please include:

- the Farranest version (`farranest version`) and how you run it;
- the steps to reproduce, and what you expected;
- the impact as you see it.

You can expect an answer within 7 days. When a fix is released, the advisory is published and credits you if you want.

## Supported versions

Only the latest release gets security fixes while the project is on 0.x.

## Scope

Farranest is meant for a trusted home network. The panel must not be exposed to the internet, so a report that needs it to be exposed is out of scope unless it also works from the LAN. The public status page (off by default, on its own port) is made to be reachable by anyone, so reports about it are in scope. Issues in a third-party tool Farranest talks to, such as Docker, your reverse proxy or an AI provider, belong to that project.

The threat model, what Farranest protects and the risks it accepts are described on the [Security page](https://farravid.github.io/farranest/security/) of the docs and, in full, in [docs/threat-model.md](docs/threat-model.md).
