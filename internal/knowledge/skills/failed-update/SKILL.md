---
name: failed-update
description: An app that broke after updating, an update that failed, was reverted or does not appear.
---

1. Look: diagnose with the container shows whether the failure started with the update, and the log of that moment; list_update_runs and get_update_run the versions and the step it stopped in; get_update the release notes. If the first error of the new version is missing, search_container_logs from the moment it started. Done when you have both versions and the first error of the new one.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| Farranest already went back to the old version | The check after the update failed | The app is fine: explain the error, and what the new version asks for |
| The log asks for a renamed or missing variable, or a new path | A breaking change in the release | propose_update_fix; or edit_app_config on the compose file, which read_app_file shows as it is now |
| "migration failed", "database version is newer" | The data was already converted | The old version may not read it: restore the data from before, with the old version |
| It broke and nothing else changed | A bug of the new version | revert_update |
| The image could not be downloaded | Registry, network or rate limit | Try again later with apply_update; nothing changed in the app |
| No update appears and there is one | The tag is fixed, or the check is old | check_updates; a fixed tag is changed in the compose file |
| System packages half installed | apt or dpkg was cut short | list_system_updates; the machine's "remedy-" task if there is one |

3. Going back and fixing forward are exclusive: go back when the app is needed now, fix forward when the release says what changed. Say which one you chose and why.
4. Check with check_monitor and with list_containers for the version now running. Done when the app answers on the version you intended.
