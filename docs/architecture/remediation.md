# Remediation loop and runbooks

Code: `internal/httpapi/remediation.go`, `internal/runbooks`.

## Remediation loop

1. An incident opens → webhook `alert.opened`.
2. An agent reads context (`get_incident`, `container_logs`, `get_machine`).
3. It does **one reversible action** (`run_runbook`, `restart_container`,
   `restart_unit`, `open_maintenance`) naming the incident (`incidentId` in
   MCP, `X-Farranest-Incident` in the API). A key that omits it still counts
   against the open incident of what it touches.
4. Farranest records the attempt (`remediations`) and waits the verification
   window (300 s; 30–1800 with `X-Farranest-Verify-Seconds`).
5. Closed → `resolved`, and the recovery notice says who fixed it. Still open →
   `unresolved`, `escalated`, top-priority ntfy and `alert.escalated`. At most 3
   attempts per incident and actor; the fourth gets 429 and escalates. A
   runbook run counts as one attempt.

## Runbooks

`internal/runbooks` has one built-in runbook, **`restart`**, for any
container in the inventory. Custom recipes were removed: fixed steps are what
tasks are for.

- `target` is `<machineId>:<name>` (or the name if only one machine has it).
  Steps are built at start: 3 min of maintenance per container for its monitors → restart → wait
  healthy (120 s) → restart and wait, one by one, the running containers of the
  same machine that use its network (`network_mode: container:`/`service:`) →
  close maintenance and verify (180 s). Unknown or ambiguous targets get 400
  `bad_target`.
- Every step is a `Do` call: `maintenance` and `container` need `restart`;
  `wait_container` and `verify` need `read`. A runbook never deletes and has no
  step that runs a command.
- `dryRun: true` validates and describes. Runs are stored (`runbook_runs`) with
  each step's result, audited, and carry `Idempotency-Key`,
  `X-Farranest-Runbook-Run` and `X-Farranest-Incident` on their steps.
