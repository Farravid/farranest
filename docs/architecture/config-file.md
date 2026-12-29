# Configuration file

Code: `internal/configfile`.

`internal/configfile` applies the YAML file at `FARRANEST_CONFIG_PATH`. It
polls every 10 s and acts when two reads match, also at start, because a bind
mount or a git checkout gives no reliable file event. The whole file is parsed
and checked before anything is written; monitors (`Engine.ApplyManaged`), notification
settings and the file's state then go in one transaction. Locks are taken in
the order engine, settings, transaction.

`config_monitors` maps each key of the file to a monitor id. That row outlives
the entry (`active=0`), so a key that returns finds its monitor and history.
An entry that leaves the file archives its monitor. Any problem keeps the last
good version, which is simply what the database holds, and is notified once
(the state in `kv` remembers which one was told).

The read-only rule lives in the engine and in `settings`, not in the handlers,
so the API, MCP, autopilot and undo all meet it (`uptime.ErrManaged`, 409
`managed`). `ApplyManaged` and the web's changes each check, write and update
memory under one hold of the engine's lock, so neither overwrites the other.

`config_monitors.adopt` is the number the entry carried when it was last
applied: each number is acted on once, so an exported file taken to another
Farranest does not later grab an unrelated monitor.

Problems never quote a value from the file or the name in a secret reference,
since either may be a password in the wrong place.
