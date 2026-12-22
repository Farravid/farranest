## 🚨 Note: If you were using SigNoz from v0.44.x and prior, you will need to run the migration steps after upgrading to v0.45 to migrate your existing dashboards (if any) - [Docs](https://signoz.io/docs/operate/migration/upgrade-0.45)

---

## 🚀 Features

* Feat: integrations: clickhouse (#4879) a contributor
* feat: introducing collapsable rows for dashboards  (#4806) a contributor
* feat: sort tags and events in trace detail (#4962) a contributor
* feat: added test cases for pipeline pages (#4872) a contributor
* feat: added tooltips for facing issue btn (#4948) a contributor
* feat: show milliseconds in timestamp in logs views (#4949) a contributor

## 🐛 Bug Fixes

* fix: prevent page from crashing in case items in filters is null (#4964) a contributor
* fix: make integrations available for the ee cloud user (#4963) a contributor
* fix: add read-in-order config (#4918) a contributor
* Revert "fix: step interval not getting updated on time range change" (#4955) a contributor
* fix: text change for saved views in traces (#4953) a contributor
* fix: add safety checks to handle null response from query range API (#4939) a contributor
* fix: fixed facing issue btn alignment issue (#4936) a contributor
* fix: ch queries sending builder as query type in query range api for exceptions alerts (#4941) a contributor
* fix: time interval not getting updated in case of edit dashboard (#4940) a contributor
* fix: step interval not getting updated on time range change (#4944) a contributor
* fix: value panel restriction should be on enabled queries (#4934) a contributor
* fix: metric limit works with cache (#4935) a contributor
* fix: dont enrich if non empty keys are not same (#4930) a contributor

## 🧰 Maintenance

* chore: disallow small step intervals for large durations (#4950) a contributor
* chore: update facing issues text (#4942) a contributor
* chore(deps): bump express from 4.18.2 to 4.19.2 in /frontend (#4840) a contributor
* chore: [SIG-583]: Jest coverage collection config (#4920) a contributor
* [Snyk] Security upgrade axios from 1.6.2 to 1.6.4 (#4341) a contributor
* [Snyk] Security upgrade nginx from 1.25.2-alpine to 1.26-alpine (#4913) a contributor

**Full Changelog**: https://github.com/SigNoz/signoz/compare/v0.44.0...v0.45.0
