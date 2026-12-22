Keeping your team’s knowledge secure is a priority for us. In Docmost v0.98.0, we rebuilt our official Docker image on a hardened base maintained by Docker ([DHI](https://www.docker.com/products/hardened-images/)) and removed packages Docmost doesn’t need to run. That reduces the image’s attack surface and leaves fewer components to patch. Read the upgrade notes below before updating.

This release also brings page covers, user profiles, custom space homepages, a calendar view for bases and comment resolution moved to the free community edition, plus major upgrades to templates and page verification.

## Hardened Docker image
The official Docker image is now built on Docker Hardened Images. It ships only what Docmost needs to run, with no shell or package manager inside, which cuts the image from 210 MB to 126 MB and leaves fewer packages that can carry vulnerabilities.

### Check your setup if you customized the container
The image no longer includes `pnpm`, a shell, `curl` or `wget`. Most setups need no changes, but update yours if it uses any of these:

**Container command.** Replace `pnpm start` with `node dist/main`.

If you use `curl` for Healthcheck, replace `curl` with Node, and use the exec form (`CMD`, not `CMD-SHELL`):

```yaml
healthcheck:
  test: ["CMD", "node", "-e", "fetch('http://localhost:3000/api/health').then(r => process.exit(r.ok ? 0 : 1)).catch(() => process.exit(1))"]
```

Shell access commands like `docker exec -it docmost sh` no longer work.


# Highlights
- User profiles, with a profile card when you hover over a mention
- Page covers
- Resolve comments moved from paid to free
- Custom space homepage: choose which page opens when someone visits a space
- Space archive
- Default workspace language
- Custom message on invitations
- Chemistry formulas in math blocks
- New audio player
- Other bug fixes and enhancements

## Paid editions
- Calendar view for bases
- **Verification resets after edits**: editing an approved page sends it back to draft, so it has to be approved again. Edited verified pages are marked as having unverified changes. Verifiers are notified and can review exactly what changed since the last approval.
- **Templates enhancement**: new variables, filled in when a page is created from the template. New placeholders, hint text that disappears on typing. Attachments are now supported.
- **Announcements**: show a banner across the workspace, to signed-in members or to everyone. 
- **Microsoft 365**: embed SharePoint and OneDrive folders and documents.
- CSV import for bases
- **Disable export**: turn off page exports for the whole workspace or for single spaces.
- **API keys**: New read-only access option. "No expiration" has been removed, and custom expiry dates are limited to 3 years.
- **MCP**: new `list_templates` and `get_template` tools, and `create_page` can now create a page from a template.

## Screenshots
### Calendar view
<img width="1405" height="596" alt="image" src="https://github.com/user-attachments/assets/a08d23e0-fea6-418d-ba21-69648f3ee95b" />

### Bases CSV Import
<img width="1386" height="812" alt="image" src="https://github.com/user-attachments/assets/3d53b54e-f422-471f-a6d9-601ccaf6f496" />

### Page covers
<img width="1451" height="908" alt="docmost_cover_photo_1" src="https://github.com/user-attachments/assets/1f586916-c56b-4b24-bea7-fab06549806f" />

### Announcements
<img width="1254" height="393" alt="image" src="https://github.com/user-attachments/assets/8fcfc391-d3c9-494c-a0f7-8d4b8c3c25a3" />

### Microsoft 365 (SharePoint)
<img width="1197" height="377" alt="image" src="https://github.com/user-attachments/assets/7094f2e7-8def-4b2c-807b-3c07da8b5f49" />

### User profile page
<img width="1215" height="606" alt="image" src="https://github.com/user-attachments/assets/8c5268fa-982d-4e7a-b36a-6d811c068d18" />

### Template variables
<img width="1248" height="674" alt="image" src="https://github.com/user-attachments/assets/86d523a4-3bdc-46b9-b1ae-11d72b686b9f" />

**Template usage**
<img width="1437" height="866" alt="image" src="https://github.com/user-attachments/assets/3ffe5fc9-6320-4a57-92c5-4dd3612d2293" />

### Enhanced audio player
<img width="1125" height="164" alt="image" src="https://github.com/user-attachments/assets/8fd08895-defa-449f-8723-2c9c89bcc253" />

## What's Changed
* refactor: align cookie options in https://github.com/docmost/docmost/pull/2623
* feat(editor): render mhchem chemistry formulas in https://github.com/docmost/docmost/pull/2616
* feat: update workspace invitations in https://github.com/docmost/docmost/pull/2626
* chore(deps): package updates in https://github.com/docmost/docmost/pull/2624
* feat: render mermaid diagrams with Pele in https://github.com/docmost/docmost/pull/2622
* fix: prevent premature cell commit during IME composition in BaseView in https://github.com/docmost/docmost/pull/2617
* fix: clear npm cache after installing pnpm in the docker image in https://github.com/docmost/docmost/pull/2627
* fix(editor): drop the outline on the active link in https://github.com/docmost/docmost/pull/2628
* fix(templates): create pages through the page service in https://github.com/docmost/docmost/pull/2629
* fix: URL-encode the S3 CopySource so attachments with non-ASCII names are copied in https://github.com/docmost/docmost/pull/2508
* fix(storage): remove empty directories after deleting local files in https://github.com/docmost/docmost/pull/2630
* perf(editor-ext): assign unique ids in a single pass in https://github.com/docmost/docmost/pull/2631
* fix: properly handle file upload streams in https://github.com/docmost/docmost/pull/2632
* chore(deps): package updates in https://github.com/docmost/docmost/pull/2633
* fix(ai-chat): make page search work across languages in https://github.com/docmost/docmost/pull/2634
* refactor(ai): replace langchain text splitter with local module in https://github.com/docmost/docmost/pull/2635
* chore(server): make react-email a dev dependency in https://github.com/docmost/docmost/pull/2637
* chore: disable node web storage in the docker image in https://github.com/docmost/docmost/pull/2638
* chore: update turndown in https://github.com/docmost/docmost/pull/2639
* fix: accept slug ids when moving pages in https://github.com/docmost/docmost/pull/2640
* feat: hardened Docker image in https://github.com/docmost/docmost/pull/2636
* chore: update default dockerfile in https://github.com/docmost/docmost/pull/2643
* fix(editor): correct caret and block placement on plain-text paste in https://github.com/docmost/docmost/pull/2644
* fix: accept slug ids when listing sidebar pages in https://github.com/docmost/docmost/pull/2646
* feat: default workspace language in https://github.com/docmost/docmost/pull/2649
* fix: public page markdown copy button bug in https://github.com/docmost/docmost/pull/2650
* refactor: export mentions in https://github.com/docmost/docmost/pull/2652
* refactor: align shares with space sharing settings in https://github.com/docmost/docmost/pull/2651
* feat: space archive in https://github.com/docmost/docmost/pull/2659
* feat: page covers in https://github.com/docmost/docmost/pull/2660
* feat: custom space homepage in https://github.com/docmost/docmost/pull/2662
* New Crowdin updates in https://github.com/docmost/docmost/pull/2661
* fix stale editor.isEditable bug in https://github.com/docmost/docmost/pull/2655
* feat: embed Google Docs, Sheets and Slides as previews in https://github.com/docmost/docmost/pull/2666
* feat: enhance page verifications in https://github.com/docmost/docmost/pull/2670
* feat: add custom message to invitations in https://github.com/docmost/docmost/pull/2669
* feat: support audit and ai search in cloud in https://github.com/docmost/docmost/pull/2671
* feat(ee): Microsoft 365 in https://github.com/docmost/docmost/pull/2673
* fix: normalize redirect paths in https://github.com/docmost/docmost/pull/2672
* fix: nest and lift list items with the toolbar indent buttons in https://github.com/docmost/docmost/pull/2677
* fix: docx export in https://github.com/docmost/docmost/pull/2676
* fix: move the innermost list item with Tab in mixed nested lists in https://github.com/docmost/docmost/pull/2678
* fix: unread notification count in https://github.com/docmost/docmost/pull/2679
* feat(audit): log PDF and base CSV exports in https://github.com/docmost/docmost/pull/2680
* refactor(integrations): list available integrations at the root route in https://github.com/docmost/docmost/pull/2682
* perf(search): rebuild tsvectors only when the indexed text changes in https://github.com/docmost/docmost/pull/2684
* refactor: keep page trees within their space in https://github.com/docmost/docmost/pull/2681
* feat(ee): announcements in https://github.com/docmost/docmost/pull/2683
* New Crowdin updates in https://github.com/docmost/docmost/pull/2668
* fix(collab): skip database migrations on the collab server in https://github.com/docmost/docmost/pull/2685
* feat(ee): disable export in https://github.com/docmost/docmost/pull/2653
* fix: update packages in https://github.com/docmost/docmost/pull/2688
* New Crowdin updates in https://github.com/docmost/docmost/pull/2687
* test(editor): leave tab strip drop cursor cleanup to the plugin in https://github.com/docmost/docmost/pull/2691
* chore(client): disable node web storage in vitest in https://github.com/docmost/docmost/pull/2690
* perf(editor-ext): faster array diff for page history compare in https://github.com/docmost/docmost/pull/2689
* feat(history): highlight formatting-only changes in https://github.com/docmost/docmost/pull/2692
* fix: skip unchanged history versions in https://github.com/docmost/docmost/pull/2693
* feat(ee): API key scopes in https://github.com/docmost/docmost/pull/2694
* feat(history): configurable page history interval in https://github.com/docmost/docmost/pull/2696
* fix(history): record versions for pages with no content in https://github.com/docmost/docmost/pull/2697
* fix(history): let wide tables scroll in the history modal in https://github.com/docmost/docmost/pull/2699
* fix: base cursor precision in https://github.com/docmost/docmost/pull/2701
* refactor: list shares through the share service in https://github.com/docmost/docmost/pull/2703
* feat(ee): base csv import in https://github.com/docmost/docmost/pull/2700
* fix(ee): cap API key expiration at 3 years in https://github.com/docmost/docmost/pull/2704
* refactor(mail): adjust account email links in https://github.com/docmost/docmost/pull/2705
* feat: status filter for space, announcement and member lists in https://github.com/docmost/docmost/pull/2706
* fix: reload member lists after a member's status changes in https://github.com/docmost/docmost/pull/2707
* fix: editor performance in https://github.com/docmost/docmost/pull/2702
* fix: editor patches followup in https://github.com/docmost/docmost/pull/2708
* refactor(user): tidy the update flow and tests in https://github.com/docmost/docmost/pull/2722
* refactor: member list fields in https://github.com/docmost/docmost/pull/2710
* fix: treat blank env values as unset in https://github.com/docmost/docmost/pull/2723
* fix: history diff and diagrams in https://github.com/docmost/docmost/pull/2721
* feat(editor): custom audio player in https://github.com/docmost/docmost/pull/2724
* fix: insert mentions on Enter in comment and chat editors in https://github.com/docmost/docmost/pull/2725
* fix: keep percent-encoding in sanitized urls in https://github.com/docmost/docmost/pull/2726
* fix(base): select options and row modal field borders in https://github.com/docmost/docmost/pull/2727
* fix: keep all page permissions when copying to another space in https://github.com/docmost/docmost/pull/2732
* fix: handle missing default group in https://github.com/docmost/docmost/pull/2731
* fix(editor): stop at gap cursors on table cell edges in https://github.com/docmost/docmost/pull/2733
* refactor: user record fields in https://github.com/docmost/docmost/pull/2734
* feat: support attachments in templates in https://github.com/docmost/docmost/pull/2730
* fix(base): kanban card fields in https://github.com/docmost/docmost/pull/2735
* fix: template title padding in https://github.com/docmost/docmost/pull/2736
* fix: keep pdf files in page exports in https://github.com/docmost/docmost/pull/2714
* feat: new version check endpoint in https://github.com/docmost/docmost/pull/2738
* fix: stop the page from scrolling up while dragging blocks in Firefox in https://github.com/docmost/docmost/pull/2509
* feat: mcp template tools in https://github.com/docmost/docmost/pull/2739
* feat: user profiles in https://github.com/docmost/docmost/pull/2740
* fix(i18n): add missing strings to the en-US translation source in https://github.com/docmost/docmost/pull/2716
* feat: smart date editor in https://github.com/docmost/docmost/pull/2741
* New Crowdin updates in https://github.com/docmost/docmost/pull/2695
* fix: paid feature notices, move "resolve comment" to core in https://github.com/docmost/docmost/pull/2743
* fix: license list wording in https://github.com/docmost/docmost/pull/2744
* fix: close mobile sidebar on outside tap in https://github.com/docmost/docmost/pull/2745
* fix: show alt badge only on hover or selection in https://github.com/docmost/docmost/pull/2746
* feat(ee): calendar in https://github.com/docmost/docmost/pull/2737
* chore: sync branch in https://github.com/docmost/docmost/pull/2747
* New Crowdin updates in https://github.com/docmost/docmost/pull/2742
* fix(history): fit the history modal to short windows in https://github.com/docmost/docmost/pull/2751
* fix: hide admin settings ui fields in https://github.com/docmost/docmost/pull/2752
* feat: template placeholders in https://github.com/docmost/docmost/pull/2749
* feat: template variables in https://github.com/docmost/docmost/pull/2750
* feat(page-cover): replace Clouds with Split slate in https://github.com/docmost/docmost/pull/2753
* feat(sso): redirect failed sign-ins to an error page in https://github.com/docmost/docmost/pull/2755
* fix: collab persistence, heading link tooltip and last editor on recent pages in https://github.com/docmost/docmost/pull/2754
* feat(editor): smooth page navigation and preserve local drafts in https://github.com/docmost/docmost/pull/2756
* perf(editor): check the page lock alongside the page request in https://github.com/docmost/docmost/pull/2759
* perf(client): prefetch pages and lists on hover in https://github.com/docmost/docmost/pull/2758
* fix: hide trashed favorites and show the trash banner on bases in https://github.com/docmost/docmost/pull/2760
* chore: update pnpm in https://github.com/docmost/docmost/pull/2757
* New Crowdin updates in https://github.com/docmost/docmost/pull/2748
*
* v0.98.0 in https://github.com/docmost/docmost/pull/2761
