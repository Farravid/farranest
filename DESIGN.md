# Farranest design

Farranest is an operations tool. People open it to learn whether anything is wrong and, if so, to fix it. Judge every
screen by how fast it answers «is everything fine?» and by how little it asks for attention when everything is.

This file is the reference for building or rebuilding a page. Exact values live in `src/styles/tokens.css`; shared
components live in `src/styles/base.css` and `src/components/ui.tsx`; page-specific styles go in `src/styles/app.css`.
Read the section for what you are building; the **Page recipe** at the end is the checklist.

## Character

- **Calm and exact.** A healthy homelab looks quiet: sage neutrals, one plum accent, status colour only where there
  is a status.
- **Dense, not crowded.** Many rows per screen (tables of 32 px rows, grids of small cells), with whitespace between
  groups instead of borders around every item.
- **Nesting.** A homelab is things inside things: network → machine → compose project → container → app. Show that
  containment where it helps (grouped tables, Overview's map summary) rather than flat lists.
- **Signature.** The status mark: one shape per state, and a ring that spreads once when a mark changes state.
- **Logo.** A bowl (the nest, two curves) with a plum dot inside, what is being looked after. `FarranestMark` in
  `src/lib/icons.tsx`; standalone file `docs/logo.svg`; favicon `public/icon.svg` follows the system theme.

## Tokens

Light is the default palette; the app follows the system theme until the person picks one (top bar toggle, Settings ›
Appearance, palette). Use the CSS variables, never raw hex in components.

### Colour

| Token | Light | Dark | Use |
|---|---|---|---|
| `--bg` | `#f1f3f0` | `#121512` | Page background behind the sheet; sidebar and top bar; wells |
| `--bg-sunken` | `#e9ece7` | `#0e110e` | Table headers, disabled inputs, code |
| `--surface` | `#fafbf9` | `#191d19` | The content sheet, panels, inputs, menus |
| `--surface-2` | `#e4e8e2` | `#222822` | Hover, quiet fills, neutral badges |
| `--surface-3` | `#d9dfd6` | `#2b322b` | Pressed, skeleton highlight |
| `--line` / `--line-strong` | `#d5dbd2` / `#b3bdaf` | `#2b322b` / `#3f4a3f` | Hairlines / control borders |
| `--branch` | `#9aa696` | `#566354` | Tree and trunk connectors only |
| `--text` / `--text-2` / `--text-3` | `#1a1f1a` / `#454e44` / `#58625a` | `#e8ece6` / `#aab4a8` / `#8a9588` | Primary / secondary / tertiary text |
| `--accent` | `#7a3a65` | `#e5a9d1` | Plum: primary action, selection, focus, current tab |
| `--on-accent` | `#ffffff` | `#121512` | Text on accent |
| `--ok` | `#2a7330` | `#6ccb74` | Up |
| `--warn` | `#835600` | `#e2b04a` | Degraded, threshold near |
| `--down` | `#b3261e` | `#ff7366` | Down, failed, destructive |
| `--maint` | `#3e58a6` | `#a0b3ff` | Maintenance window |
| `--unknown` | `#58625a` | `#8a9588` | No data, paused |

Each status has a `-soft` variant (10–13 % alpha) used only as a badge or chip fill. Every text and status colour is
at least 4.5:1 on `--surface`, `--bg` and `--surface-2`, and status text on its own soft fill is at least 4.9:1. When
you add a colour, check it with the WCAG formula against those three backgrounds.

Rules:

- Status colours mean status and nothing else. A chart series, a category or a decoration takes `--text-2`, the
  accent, or a neutral.
- The accent is never green, amber or red, so it cannot be mistaken for a state. One filled plum button per view.
- Plum is the only hue outside status. Gradients, glows and tinted page backgrounds are out.

### Type

- **Atkinson Hyperlegible Next** for the interface and **Atkinson Hyperlegible Mono** for data: IPs, hostnames,
  versions, digests, durations, percentages in tables, keyboard hints. Both self-hosted from `src/assets/fonts`
  (SIL OFL 1.1, licence files beside them). Add weights through the variable axis (200–800); add no other family.
- Scale: 12 (`--text-xs`) labels and table headers · 13 (`--text-sm`) table cells and secondary text · 14
  (`--text-base`) body · 17 (`--text-h2`) section titles · 28 (`--text-xl`) page title.
- Weights: 400 body, 600 titles, names and buttons, 700 only for the brand.
- Numbers in columns use `.num` (tabular figures); a number with its unit keeps a space: `42 ms`, `91 %`, `7.3 TB`.
- Sentence case everywhere, including buttons and headings. Uppercase tracked labels are out.

### Space, radius, density

- Spacing steps: 4 · 8 · 12 · 16 · 20 · 24 · 32 · 40 · 48 (`--s-1` … `--s-12`). Within a group 4–12; between
  groups 24–32. Vary the gap with the relationship; a page where every gap is the same reads as a list of parts.
- Radii: `--r-sm` 6 inputs, badges, kbd · `--r-md` 10 nav items, menus, icon buttons, table frames · `--r-lg` 16
  sheet, panels, dialogs · `--r-full` buttons, chips, segmented controls, toasts.
- Density (from the dense directions A and C of the design rounds):
  - Table rows `--row-h` 32 px; `--row-h-compact` 28 px for long inventories (monitors, containers, packages).
  - Controls `--control-h` 32 px, small 28 px.
  - Group rows of a table are a 26 px band (`tr.table__group`), not a separate card.
  - Group services or containers in columns of narrow tables (name, latency, 24 h uptime) rather than in tiles.
  - A page header plus a strip of figures (count, uptime, last check) replaces a row of stat cards.
  - At 1440×900 the first screen of a list shows at least 20 rows.
- Shadows: only for things that float (menus, palette, dialogs, toasts: `--shadow-pop`) and the current nav item
  (`--shadow-raise`). Panels are separated by a hairline, never by shadow.
- Motion: 120–320 ms with `--ease-out`. The only authored animation is the status ring (`data-flash`). With reduced
  motion the ring still appears, without spreading.

## Layout and navigation

The shell (`src/components/Shell.tsx`) is a sage frame: sidebar on the left, top bar along the top, and the page in
a rounded `--surface` sheet (`.main`). Pages render inside `<div className="page">`, which has one width (max `--page-max`
1600 px, 32 px side padding) for every section so content does not jump between sections. On a wider sheet the page
sits in the middle and the section tabs (`.main > .subnav`) line up with it; the spare room is split on both sides.

Six sections; `SECTIONS` in `src/lib/routes.ts` is the single list. A section with subviews gets underline tabs
(`.subnav`) at the top of the sheet; a page does not draw its own section tabs.

| Section | Route | Subviews (tabs) |
|---|---|---|
| Overview | `/` | — |
| Monitors | `/monitors` | Monitors, Incidents (`/monitors/incidents`), Maintenance (`/monitors/maintenance`) |
| Infrastructure | `/infrastructure` → `/infrastructure/machines` | Machines, Network (`/infrastructure/network`), Map (`/infrastructure/map`) |
| Containers & Updates | `/containers` | Containers, System packages (`/containers/system`) |
| Automation | `/automation` → `/automation/tasks` | Tasks, Backups (`/automation/backups`), Pilot (`/automation/pilot`), House review (`/automation/review`), Activity (`/automation/activity`) |
| Settings | `/settings/:section` | Own side nav in four groups: Personal, Monitoring, Security, Developers |

- Legacy paths (`/uptime`, `/machines/:id`, `/updates`, `/tasks`, `/agents`, `/settings/general`…) are rewritten by
  `canonical()` in `src/lib/routes.ts`. `Link` and `navigate()` pass every path through it, so an old link in a page
  still lands right; write new links with the new paths anyway.
- **Need attention** has one definition: an open incident that no other incident explains (`endedAt` empty,
  `suppressedBy` empty). Incidents on a monitor count in the Monitors badge, the rest (machine thresholds, disks) in
  the Infrastructure badge, and the top bar shows the sum. Compute it with `useAttention()` from `Shell.tsx`; a page
  that shows the same number must use the same hook so the three places agree.
- Overview's badge counts decisions waiting for the person (`/review` approvals), drawn quiet (not red).
- Overview is a column of sections from a fixed catalog (`internal/overview`, drawn in `OverviewSections.tsx`): status
  strip, Needs attention, Waiting for you, machines, services, the homelab map, backups and tasks, pending updates,
  weather. Each person shows, hides and orders them with «Arrange» (saved per user on the server, «Restore defaults»).
  The weather is off by default. The map section (`GET /map/summary`, built by `diagrams.Summarize` from the same facts
  as the diagrams) needs neither archify nor AI; it took the place of «Where things live», whose saved id `tree` the
  server reads as `map`. Two half-width sections in a row share a line; any other section takes
  the full width. «Waiting for you» is the only inbox of decisions; there is no Settings page for approvals.
- Chat is a side panel (`ChatDrawer`), opened from the top bar; it exists only when an AI connection is enabled
  (`/chat/status`). Any «ask the assistant» button follows the same rule.
- Command palette: Ctrl K, ⌘ K or `/`. Every new page adds itself to the «Go to» list in `CommandPalette.tsx`.
- Mobile (< 640 px): the sidebar becomes a bottom bar with Overview, Monitors, Infra, Containers and More (a sheet
  with Automation and Settings); search moves into the top bar.

## Components

Use these classes and components; add a new one here before using it on a second page.

| Component | Markup | States and rules |
|---|---|---|
| Button | `.btn` (secondary: border), `.btn--primary` (filled plum), `.btn--ghost`, `.btn--danger` (red outline; filled inside a dialog), `.btn--sm` | Pill. Hover darkens the fill; `:disabled` 50 % opacity; `aria-busy` while saving. One primary per view; a pair is primary + secondary («Update» / «Not now»). Icon 16 px before the label. |
| Icon button | `.icon-btn` | 32 px, `aria-label` always; for toolbars and row menus. |
| Status mark | `<StatusDot status>` / `<LiveDot>` (`.dot`) | up: filled dot · degraded: dot with half ring · down: dot with full ring · maintenance: ring with a bar · unknown/paused: hollow ring · off/retired: faint hollow ring · pending: plum hollow ring. Always has an accessible name. `LiveDot` flashes once on change. |
| Badge | `<StatusBadge>`, `.badge`, `.badge[data-status]`, `.badge--accent` | Pill, 22 px, 12 px semibold on a soft fill. For a short attribute (patch, low risk, this host). Status badges carry the mark. |
| Login mark | `<LoginMark login>` (`.login-mark`) | A padlock, 13 px in `--text-3`, next to the name of a service whose link the reverse proxy puts behind a sign-in; nothing when it has none. Its text opens on hover, on focus and on tap, and is its accessible name. Never a status colour: it is a fact, not a problem. |
| Managed mark | `<ManagedBadge>`, `<ManagedNote>` (`pages/ConfigFile.tsx`) | For what the configuration file decides: a neutral badge «From file» next to the name or the switch, and on a detail or form an `.explain` box that says where to change it. Its controls stay visible inside a disabled `fieldset`; edit, pause and delete are removed, not disabled. |
| Panel | `.panel` › `.panel__header` (`.panel__title`) › `.panel__body` › `.panel__foot` | Hairline border, 16 px radius, same fill as the sheet. For a group with its own title and actions. A quiet box without a border is `.well` (decision cards). |
| Dense table | `.table-wrap` › `table.table` (`.table--compact`) | Header band on `--bg-sunken`, 12 px semibold labels. 32/28 px rows, hairlines between rows, row hover `--bg`. Numbers right-aligned (`.num` or `data-align="end"`), in mono at 12 px. Group band `tr.table__group`. The first cell holds the status mark and the name; the name links to the detail. |
| Row list | `.list` › `.list__head` › `.mrow` | The older two-line row list. Prefer the dense table for new pages. |
| Filter chips | `.filter-tabs` › `button[aria-pressed]` with `.count` | Pill chips with the count in mono. Selected: plum outline and soft fill. One axis per chip row; a second axis gets a second row or a segmented control. |
| Tabs | `.tabs[role=tablist]` › `button[role=tab][aria-selected]`; section tabs `.subnav` | Underline in plum under the current tab. For views of one thing (a machine's systemd, disks, thresholds). Never `aria-pressed` on a tab. |
| Segmented | `<Segmented>` (`.segmented`) | 2–4 exclusive options (range 24 h / 7 d / 30 d, theme). Pill track, current option raised. |
| Form field | `<Field label hint error>` + `.input` / `.select` / `.textarea`; `<Switch>`; `.form-grid` | Label above in 13 px semibold; hint below in `--text-3`; error replaces the hint in `--down` with `aria-invalid`. Focus: 2 px plum ring. Units go in the label or a suffix, never only in the hint («Check every (minutes)»). One save button per form, at the form's foot. |
| Toast | `useFeedback().toast({ text, tone, undo })` | Inverted pill at the bottom centre; error tone filled red. Offer Undo when the action can be undone. |
| Dialog | `useFeedback().confirm({ title, body, action, danger })`, `.dialog` | For destructive or irreversible actions only. Title is the question, the action button repeats the verb («Delete monitor»). |
| Menu | `<Menu items>` | Row overflow actions; destructive items marked `danger` and last. |
| Empty state | `<EmptyState icon title body action>` | Says what is missing and the one action that fills it. |
| Loading | `<Skeleton>`, `<SkeletonRows>` | Skeletons in the shape of the content; never a spinner for a page. |
| Error | `<ErrorState error onRetry>`, `<Forbidden>` | Plain cause, a retry, details folded. |
| Page header | `<PageHeader title sub actions back>` | 28 px title; `sub` is one line of figures or purpose; actions right. |
| Header figures | `.figures` › `span[data-tone]` | The `sub` of a list page: counts joined by «·» («29 checks · 3 need attention · 99.8 % uptime 24 h»). Only a count of problems takes a colour (`data-tone`); the attention count comes from `useAttention()`. |
| Figure row | `dl.figure-row` (`--meters`, `--plain`) › `div` › `dt` + `dd` (+ `.figure-row__sub`) | Labelled values in a row, label above, value in mono below. Replaces stat cards on detail pages. `--meters` adds a meter under each value. |
| Key-value strip | `dl.kv-strip` | One line of facts under a detail title (hostname, system, agent). Empty facts are left out, not shown as «—». |
| State cell | `.state-cell[data-status]` › mark + `.state-cell__word`; `.cell-name` + `.cell-reason[data-status]` | First column of status tables: mark, word, «· since». The word hides below 640 px. The reason line under the name takes the problem's colour. |
| Percentage meter | `<PctMeter value label>` (`.pct-meter`, `--wide`) | Number in mono and a 48 px bar, for table cells (CPU, RAM, fullest disk). |
| Check list | `<MonitorPicker>` (`.check-list`) | A searchable scrolling list of checkboxes for picking many items (dependencies, monitors in a window). Chosen items first. |

## Status and charts

- Every status shows a mark (shape) and, where there is room, the word: «Down · 45 min». Colour is never the only cue.
- Put the reason next to the problem in the problem's colour: «Returns 429 (Too Many Requests): reachable but
  limited». Healthy rows carry no message.
- Heartbeat history: a strip of narrow bars, one per check, coloured by status; empty checks in `--surface-2`.
- 24 h overview strip: one cell per hour, coloured by the worst state in that hour, with time labels at the ends.
- Time series (CPU, memory, latency): one series per chart, a 1.5 px line in `--text` with a faint area, hairline
  grid, axis labels in 12 px mono, a dashed threshold line labelled «Alert at 90 %», a crosshair tooltip with the exact
  value and time. Ranges 24 h / 7 d / 30 d / 1 year as a segmented control. Charts share `src/components/charts.tsx`.
- Meters (disk full, RAM): a 4 px bar in `--text-2`, turning `--warn` above the warning threshold and `--down` above
  the alert threshold.
- Before drawing any new chart, follow the dataviz skill's rules for form and colour.

## Voice

- Write for one person running their own homelab, in plain words: «Paperless-ngx is down», «disk /srv over 90 %».
- Say what happened, then what to do: «Link CRC errors went from 0 to 2 in 24 h. Usually the SATA cable or
  connector, not the disk.»
- Buttons are verbs on the object: «Update», «Trust», «It is mine», «Not now». Avoid «OK», «Submit», «Click here».
- Numbers come from the data; a count reads «5 need attention», «All up».
- English and Spanish (`src/i18n/en.ts`, `src/i18n/es.ts`) ship together: every new key in both, same meaning, Spanish
  written as Spanish (not word for word). Text that the server produces also goes through i18n.
- Example data uses `home.arpa` and `example.com` names and documentation address ranges.

## Page recipe

To rebuild a page in this design:

1. Mount it at its route in `src/App.tsx` (see the section table) and add it to the palette's «Go to» list.
2. Wrap it in `.page`; start with `<PageHeader>`, sub-line as a strip of figures.
3. Lists are dense tables grouped by what contains them (group, machine, project); filters as chips with counts.
4. Status: marks plus words, reason beside the problem, need-attention numbers from `useAttention()`.
5. Every view has its loading (skeleton), empty and error state.
6. Both themes and both languages: check the page in light and dark, in English and Spanish, at 1440 px and 390 px.
7. Done when the page uses only tokens and the components above, every new string exists in both languages, and the
   first screen answers the page's main question without scrolling.
