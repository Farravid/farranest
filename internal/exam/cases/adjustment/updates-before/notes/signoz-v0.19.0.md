_"To err is human, to monitor is divine."_

---

# 🚨Upgrading from older versions
If you have existing alerts/dashboards data from v0.18.x and prior, you would need to migrate them using migration scripts in v0.19. - [Docs](https://signoz.io/docs/operate/migration/upgrade-0.19/) and see https://github.com/SigNoz/signoz-otel-collector/issues/130

## 🚀 Features

* feat: add default parser for logs (#2701) a contributor
* feat: feature flag is updated (#2666) a contributor
* feat: trace to logs and logs to trace is added (#2699) a contributor
* feat: don't throw error if unable to enrich metadata (#2608) a contributor
* feat: add signoz cloud button in header (#2694) a contributor
* feat: introduce feature_usage table to manage features (#2661) a contributor
* feat: add query builder to the alerts (#2657) a contributor
* feat(query-service): alerts integration with query builder v3 (#2663) a contributor
* feat: Connect Query builder with graph (#2611) a contributor
* feat: package dependency is made exact (#2644) a contributor
* feat: error rate is added (#2638) a contributor
* feat: add errorCount in top_operations API (#2636) a contributor

## 🍿 Demo

### Using the new Trace Query Builder to plot the error percentage of any service

[![Trace Query Builder](https://github.com/SigNoz/signoz/assets/83692067/fa51291f-2a0a-467a-877c-1533ae78d0d5)](http://www.youtube.com/watch?v=7_5gfucViec "Using Trace Query Builder to plot error percentage for a service in SigNoz")

## 🐛 Bug Fixes

* fix: alerts formula (#2733) a contributor
* fix: query key is made dynamic (#2735) a contributor
* fix: remove some of the frontend redundant packages (#2731) a contributor
* fix: commit lint is updated (#2732) a contributor
* fix: onBlur for groupBy (#2728) a contributor
* fix: add validations for aggregates on logs/traces datasource (#2709) a contributor
* fix: api calls (#2725) a contributor
* fix: having filter removing payload (#2706) a contributor
* fix: add support for bool values in time series result (#2713) a contributor
* fix: feature usage count (#2710) a contributor
* fix: update the resource detection processor name for GCP (#2679) a contributor
* fix(frontend): 🐛 accept zero as valid alert threshold (#2703) a contributor
* fix: count fixed columns of type bool/number (#2698) a contributor
* fix : newline is also interpreted in log json view  (#2693) a contributor
* fix: resolve gaps identified in the query builder (#2680) a contributor
* fix: query builder filter label is adopted for dark mode (#2683) a contributor
* fix: disable prometheus.NormalizeName flag (#2678) a contributor
* fix: nan aggregation values are skipped (#2664) a contributor
* fix: trim spaces from email invite (#2668) a contributor
* fix: update default PagerDuty message (#2617) a contributor
* Fix: disabled content being copied on keyDown action (#2716) a contributor
* fix: issue of new query builder v3 (#2697) a contributor
* fix: small typo in README.md (#2667) a contributor
* Fix: updating alert configuration doesnt reflect immediately (#2671) a contributor
* fix: issues on WHERE search filter (#2629) a contributor
* [Fix]: Alert Channels breadcrumbs (#2669) a contributor
* fix: changed versions of zookeeper & alertmanager (#2647) a contributor

## 🧰 Maintenance

* chore: remove the limit condition (#2737) a contributor
* chore: commit lock file (#2718) a contributor
* chore: removed some of the stage logic in the query builder (#2682) a contributor
* feat: package dependency is made exact (#2644) a contributor
* Test: added few test cases for Tooltip (#2714) a contributor
* Test: added few test cases for MessageTip (#2715) a contributor
* test: editor test case is added (#2649) a contributor
* test: added useIsValidTag.test (#2589) a contributor
* test: some of the test case is added (#2616) a contributor
* test: dashboard variable is updated (#2640) a contributor
* test: loadable component is added (#2650) a contributor
* docs: update README.md (#2724) a contributor
* chore: remove react import (#2727) a contributor
* refactor(query_builder): remove old codebase (#2686) a contributor
