After three release candidates, we are pleased to announce the official release of RAGFlow 1.0, now ready for production. Built on a complete rewrite in Go, this release significantly reduces deployment and runtime overhead and introduces an all-new Agentic Chat experience. We encourage all users to upgrade for improved stability, performance, and question answering.

### Highlights
- Rewritten in Go for lighter deployment: Docker images are approximately 10× smaller, and startup is approximately 10× faster.
- Approximately 100× greater concurrency, with substantial improvements in query latency, memory usage, and document parsing speed.
- All-new Agentic Chat: Enables multi-step reasoning and answers to complex questions through iterative retrieval, tool calls, and evidence sufficiency assessment.

### Chat and Agents
- Added Agentic Chat mode, replacing the previous Low, Medium, High, and Ultra thinking levels.
- Introduced the Jev decision model into the agent tool-calling loop to determine whether the available evidence is sufficient to answer a question.
- Added support for the Jev decision model in the Categorize agent component.
- Added storage and display of prompts, token usage, and execution time in chat history.

### Document Ingestion and Retrieval
- Unified the 12 built-in document parsers with the pipeline parsers.
- Added support for multiple ingestion pipeline DSL versions.

### Architecture and Deployment
- Migrated the message queue from Redis to NATS.
- Adopted Kvrocks for cache and checkpoint storage.
- Added Docker images for the arm64 architecture.
- Reimplemented the RAGFlow CLI in Go.

### Stability
- Fixed multiple critical bugs reported by the community and issues identified during the release candidate phase, further improving runtime stability.

### Benchmarks
- Achieved 91% accuracy on the FRAMES multi-hop question-answering benchmark using RAGFlow Agentic Chat with MiniMax M3.

### Upgrading
- From v1.0.0-rc1, rc2, or rc3: Existing data is fully compatible. You can upgrade directly.
- From v0.27.2: You can upgrade directly to v1.0.0. Data migration runs automatically when the RAGFlow Docker container starts.
- From versions earlier than v0.27.2: Follow the migration guide to complete the required intermediate upgrades before upgrading to v1.0.0.
- Back up all data before upgrading. Data migration from v0.27.2 to v1.0.0 is irreversible. If migration fails, restore the complete pre-upgrade backup before trying again.

### Compatibility and Limitations
- Deprecated API aliases are no longer supported.
- The Python SDK is unaffected.
- DeepDoc currently supports CPU environments only.

### Relative references
- Backup and upgrade guide: https://ragflow.io/docs/migration_overview
- Removed APIs: https://ragflow.io/docs/http_api_reference#removed-api-aliases


### What's Changed
* fix(parser): keep recovered PDF TOC leader lines out of the body guard in https://github.com/infiniflow/ragflow/pull/21768
* CI: Fix log tee failure in https://github.com/infiniflow/ragflow/pull/21791
* Update release notes of 1.0.0.rc3 in https://github.com/infiniflow/ragflow/pull/21793
* feat: add Wally as a model provider in https://github.com/infiniflow/ragflow/pull/21719
* add audit hooks to file APIs in https://github.com/infiniflow/ragflow/pull/21807
* add log hooks in https://github.com/infiniflow/ragflow/pull/21822
* i18n: translate pipeline version and parser settings strings in tr-TR in https://github.com/infiniflow/ragflow/pull/21819
* fix(models): honour context cancellation in driver HTTP requests in https://github.com/infiniflow/ragflow/pull/21643
* feat(vastbase): support Vastbase G100 as the metadata database in Go in https://github.com/infiniflow/ragflow/pull/20913
* fix: README.md in https://github.com/infiniflow/ragflow/pull/21828
* fix(chunker): prevent PDF child chunks from overwriting each other in https://github.com/infiniflow/ragflow/pull/21773
* test(sdk): remove explicit Python SDK test skips in https://github.com/infiniflow/ragflow/pull/21783
* fix(syncer): retain Dropbox checkpoints on download failure in https://github.com/infiniflow/ragflow/pull/21809
* fix(api): keep the datasets API error response body shape in https://github.com/infiniflow/ragflow/pull/21831
* perf(web): virtualize chat message lists in https://github.com/infiniflow/ragflow/pull/21790
* CI: add check for ASCII, disallow none ASCII code check-in in https://github.com/infiniflow/ragflow/pull/21784
* fix(anthropic): support struct json schema in tool parameters in https://github.com/infiniflow/ragflow/pull/21638
* feat(parser): hand off Markdown and HTML remote images as media refs in https://github.com/infiniflow/ragflow/pull/21764
* fix(paddleocr): handle submit request creation errors in https://github.com/infiniflow/ragflow/pull/21839
* fix(deepdoc): add cgo constraints to native configuration tests in https://github.com/infiniflow/ragflow/pull/21837
* fix: SoMark web page is missing in https://github.com/infiniflow/ragflow/pull/21710
* fix(agent): clamp dataset navigation max_docs to the default budget in https://github.com/infiniflow/ragflow/pull/21755
* feat(admin): add user search, status filtering, sorting, and CLI pagination in https://github.com/infiniflow/ragflow/pull/21729
* feat(chat): add AnySearch web search provider in https://github.com/infiniflow/ragflow/pull/20633
* refa: consolidate model access and tenant defaults in https://github.com/infiniflow/ragflow/pull/21740
* fix(ingestion): stop MinerU JSON path from inlining zip figure bytes in https://github.com/infiniflow/ragflow/pull/21803
* fix(tool): cap tool HTTP response bodies at 4 MiB in arxiv, querit, duckduckgo and yahoo_finance in https://github.com/infiniflow/ragflow/pull/21769
* fix(models): publish the provider catalog through an atomic pointer and drop the dao-side cache so concurrent readers and publishers no longer race in https://github.com/infiniflow/ragflow/pull/21749
* fix(agent): resolve DeepL and QWeather credentials from node config or DEEPL_API_KEY/QWEATHER_API_KEY instead of model-visible params in https://github.com/infiniflow/ragflow/pull/21735
* fix(dify): keep retrieval unscoped when metadata conditions are empty in https://github.com/infiniflow/ragflow/pull/21766
* test(retrieval) : add unit tests for retrieval and reranker in https://github.com/infiniflow/ragflow/pull/21611
* fix(agent): prevent checkpoint crashes and propagate component errors in https://github.com/infiniflow/ragflow/pull/21854
* fix(agent): detect webhook Begin in saved canvases in https://github.com/infiniflow/ragflow/pull/21849
* fix(file): record commit deletions without a missing status column in https://github.com/infiniflow/ragflow/pull/21796
* fix(tokenizer): replace the default fields instead of appending in https://github.com/infiniflow/ragflow/pull/21799
* test(mediacache): cover real Kvrocks lifecycle and index boundary in https://github.com/infiniflow/ragflow/pull/21851
* fix(user): use string for user id in DAO and handler lookups in https://github.com/infiniflow/ragflow/pull/21792
* fix(build): adjust onnxruntime static link flags on Darwin arm64 in https://github.com/infiniflow/ragflow/pull/21162
* release dockerhub image remove unnecessary tag in https://github.com/infiniflow/ragflow/pull/21860
* fix(chunk): number paragraph chunks by their position in https://github.com/infiniflow/ragflow/pull/21823
* perf(chunker): coalesce PDF renders and share crop workers in https://github.com/infiniflow/ragflow/pull/21850
* fix(web): restore entity type colors in knowledge graphs in https://github.com/infiniflow/ragflow/pull/21443
* fix(chunker): align PDF child previews with source positions in https://github.com/infiniflow/ragflow/pull/21853
* fix(cli): list only accepted commands in \help in https://github.com/infiniflow/ragflow/pull/21503
* fix(channels): stop leaking a goroutine per WhatsApp events reconnect in https://github.com/infiniflow/ragflow/pull/21863
* fix(channel): add limit check to qqbot response in https://github.com/infiniflow/ragflow/pull/21859
* refactor(kvrocks): remove unused Client.GetOrCreateKey in https://github.com/infiniflow/ragflow/pull/21298
* refa: remove permission service wrappers in https://github.com/infiniflow/ragflow/pull/21856
* fix(ingestion): settle a terminal task's open run before deletion in https://github.com/infiniflow/ragflow/pull/21798
* fix(agent): resolve single-brace variable references in https://github.com/infiniflow/ragflow/pull/21865
* Revert "CI: add check for ASCII, disallow none ASCII code check-in" in https://github.com/infiniflow/ragflow/pull/21873
* test: gate community-only tenant cases from EE in https://github.com/infiniflow/ragflow/pull/21874
* Update docs in https://github.com/infiniflow/ragflow/pull/21876
* feat(ingestion): emit structured lifecycle events for document-parse tasks in https://github.com/infiniflow/ragflow/pull/21711
* refactor in https://github.com/infiniflow/ragflow/pull/21875
* fix(agent): serialize HTTP fields and preserve errors in https://github.com/infiniflow/ragflow/pull/21857
* fix(agent): resolve nested subagent components in https://github.com/infiniflow/ragflow/pull/21872
* fix(agent): normalize Invoke proxy URLs and avoid panics in https://github.com/infiniflow/ragflow/pull/21855
* fix(deepseek): validate and normalize thinking effort in https://github.com/infiniflow/ragflow/pull/21852
* fix(test): remove two races that reddened the ingestion packages in https://github.com/infiniflow/ragflow/pull/21716
* fix(gmail): retain complete MIME payload when loading threads in https://github.com/infiniflow/ragflow/pull/21811
* feat: add Synap as a model provider in https://github.com/infiniflow/ragflow/pull/21818
* fix(agentic-rag): make the finalize and claims budgets configurable in https://github.com/infiniflow/ragflow/pull/21879
* test(service): gate API-token identity test out of EE builds in https://github.com/infiniflow/ragflow/pull/21885
* feat(document): one-click cancel all documents in parsing queue in https://github.com/infiniflow/ragflow/pull/21861
* fix(docker): stop the SPA fallback from masking stale hashed assets in https://github.com/infiniflow/ragflow/pull/21878
* update readme in https://github.com/infiniflow/ragflow/pull/21894
* feat(go): MonkeyOCR PDF dispatch on Go ingestion path in https://github.com/infiniflow/ragflow/pull/20469
* fix(ingestion): add process_end_at column and keep OSS ingest-log a no-op in https://github.com/infiniflow/ragflow/pull/21888
* Fix: Increase the spacing between the labels and the dropdown menus for the PDF and table parsers. in https://github.com/infiniflow/ragflow/pull/21882
* refa: derive permission identity from context in https://github.com/infiniflow/ragflow/pull/21892
* Refactor: refine response data in https://github.com/infiniflow/ragflow/pull/21858
* Revert "fix(ingestion): add process_end_at column and keep OSS ingest-log a no-op" in https://github.com/infiniflow/ragflow/pull/21897
* fix(agent): use stored log titles in tables and exports in https://github.com/infiniflow/ragflow/pull/21890
* fix(agent): pass scalar thresholds to memory retrieval in https://github.com/infiniflow/ragflow/pull/21889
* add sync audit hook in https://github.com/infiniflow/ragflow/pull/21901
* Fix: Variables within the "Wait for Input" and "Start" components of an agent are not accessible in the floating window. in https://github.com/infiniflow/ragflow/pull/21900
* remove codecov upload in https://github.com/infiniflow/ragflow/pull/21902
* refactor(common): revert OSS ingest-log collection from #21711 (keep instrumentation only) in https://github.com/infiniflow/ragflow/pull/21893
* Fix: Delete the agent log entry in https://github.com/infiniflow/ragflow/pull/21910
* Stop persisting process_end_at; recover end time from begin + duration in https://github.com/infiniflow/ragflow/pull/21906
* feat: add user ownership to resources in https://github.com/infiniflow/ragflow/pull/21914
* Feat: Add a cancel button to pause tasks that are currently running or queued. in https://github.com/infiniflow/ragflow/pull/21917
* Fix: The referenced content in chat and agent messages is being obscured. in https://github.com/infiniflow/ragflow/pull/21918
* Fix: disable ciation not working in agentic chat in https://github.com/infiniflow/ragflow/pull/21913
* fix(parser): detect Office content before selecting Go parsers in https://github.com/infiniflow/ragflow/pull/21909
* feat(web): add enterprise (ee) seam layer for build-time overlays in https://github.com/infiniflow/ragflow/pull/21908
* refa: derive service identity from context in https://github.com/infiniflow/ragflow/pull/21904
* fix(service): purge engine data from RemoveDocumentKeepFile (#20659) in https://github.com/infiniflow/ragflow/pull/20768
* fix(ingestion): share extractor concurrency across tag extraction in https://github.com/infiniflow/ragflow/pull/21891
* fix(dao): include skill spaces in auto migration in https://github.com/infiniflow/ragflow/pull/21921
* fix(es): preserve dataset and document scope in single chunk updates in https://github.com/infiniflow/ragflow/pull/21842
* fix(whatsapp): escape the gateway events session key once in https://github.com/infiniflow/ragflow/pull/21871
* docs：Restructure the Team documentation and align sharing configuration across Dataset, Agent, and Memory. in https://github.com/infiniflow/ragflow/pull/21922
* fix(file): scope commit changes to the target folder tree in https://github.com/infiniflow/ragflow/pull/21795
* feat(ocr): make MinerU parser timeout configurable via environment and setup in https://github.com/infiniflow/ragflow/pull/21832
* Refactor: Better no such name in https://github.com/infiniflow/ragflow/pull/21925
* Fix: Adjust layout of DatasetFilter component to conditionally render FilterPopover and SearchInput in https://github.com/infiniflow/ragflow/pull/21924
* Fix: Agent – ​​Incomplete display of blueprint examples when creating a wiki template in Compiler in https://github.com/infiniflow/ragflow/pull/21919
* fix(agent): populate structured output and resolve deferred a contributor in https://github.com/infiniflow/ragflow/pull/20679
* feat(gpustack): rework provider setup and fix driver issues in https://github.com/infiniflow/ragflow/pull/21903
* fix(agent): runtime fixes for tool naming, legacy sessions, tenant scoping and MCP SSRF in https://github.com/infiniflow/ragflow/pull/20558
* fix(ingestion): pass the MinerU timeout to the MonkeyOCR file_parse upload in https://github.com/infiniflow/ragflow/pull/21930
* refa: derive service identity from request context in https://github.com/infiniflow/ragflow/pull/21923
* fix(retrieval): bound rerank and KNN candidate windows in https://github.com/infiniflow/ragflow/pull/21907
* feat(ingestion): recognize image tables through the DeepDoc page pipeline in https://github.com/infiniflow/ragflow/pull/21911
* doc: fix typos in https://github.com/infiniflow/ragflow/pull/21947
* Fix: Variables inserted using shortcuts fail to display in the message node. in https://github.com/infiniflow/ragflow/pull/21946
* Fix: Chat embedded in a website: automatically scrolls down when a question is answered. in https://github.com/infiniflow/ragflow/pull/21940
* refa: derive service identity from context in https://github.com/infiniflow/ragflow/pull/21942
* Fix: Long messages in floating embedded pages overflow the message box. in https://github.com/infiniflow/ragflow/pull/21951
* Fix: The pipeline name is too long and overflows the release dialog. in https://github.com/infiniflow/ragflow/pull/21957
* fix(agent): support String and Object Invoke parameters in https://github.com/infiniflow/ragflow/pull/21953
* feat(chunker): support media context in title and manual pipelines in https://github.com/infiniflow/ragflow/pull/21111
* refa: derive connector, MCP, and memory identity from context in https://github.com/infiniflow/ragflow/pull/21952
* allow chinese words as model instance name in https://github.com/infiniflow/ragflow/pull/21948
* Fix: add system_settings seeder in https://github.com/infiniflow/ragflow/pull/21955
* perf(pdf): read page directives once per document in https://github.com/infiniflow/ragflow/pull/21950
* Fix: honor ALLOW_ANY_HOST in https://github.com/infiniflow/ragflow/pull/21949
* Fix: File Management - Move - Folder name is too long, causing visual clipping (clipping through UI elements) in https://github.com/infiniflow/ragflow/pull/21962
* Filter agent version, allow filter with alias in https://github.com/infiniflow/ragflow/pull/21943
* refactor(extractor): resolve chat model config once per run in https://github.com/infiniflow/ragflow/pull/21960
* Fix: Add a text description to the cancel-parsing button. in https://github.com/infiniflow/ragflow/pull/21966
* Fix: when agentic chat fail, show the real error in https://github.com/infiniflow/ragflow/pull/21964
* refactor(deepdoc): drop dead covered-slice+sort in GroupCells span injection in https://github.com/infiniflow/ragflow/pull/21954
* refactor(ingestion): consolidate unique* string dedup helpers into common in https://github.com/infiniflow/ragflow/pull/21961
* Fix: allow to move to root directory in https://github.com/infiniflow/ragflow/pull/21969
* ci: web not run go test in https://github.com/infiniflow/ragflow/pull/21958
* Fix: The messages in the embedded chat interface are positioned too close to the right edge. in https://github.com/infiniflow/ragflow/pull/21974
* feat(observability): carry user_name/tenant_name through IngestionLog in https://github.com/infiniflow/ragflow/pull/21968
* i18n: translate GPUStack provider setup and parse cancel strings in tr-TR in https://github.com/infiniflow/ragflow/pull/21963
* feat(ingestion): record pipeline version on operation logs in https://github.com/infiniflow/ragflow/pull/21916
* fix(agentic_rag): make the decisionhead package compile without cgo in https://github.com/infiniflow/ragflow/pull/21932
* fix(deepdoc): keep DLA-labeled body prose out of table captions in https://github.com/infiniflow/ragflow/pull/21979
* deepdoc/pdf: extend TableBuilder with FinalizeGrid and AttachSpanInfo in https://github.com/infiniflow/ragflow/pull/21980
* Fix: agent session by default should not return dsl in https://github.com/infiniflow/ragflow/pull/21989
* Fix: Deleting a pipeline bound to a dataset should not trigger an error when navigating to the file list page of a different dataset. in https://github.com/infiniflow/ragflow/pull/21985
* fix(sdk): guard Session._structure_answer against KeyError on non-streaming agent responses in https://github.com/infiniflow/ragflow/pull/21933
* fix(storage): add Content-MD5 to S3 batch delete requests in https://github.com/infiniflow/ragflow/pull/21877
* fix(go): paginate the Anthropic models list in https://github.com/infiniflow/ragflow/pull/21899
* fix(chunker): bound the crop page cache by bytes and release pages when a crop task panics in https://github.com/infiniflow/ragflow/pull/21880
* refactor(structure): read STRUCT_MAX_CHUNKS_PER_BATCH via common.GetEnvInt in https://github.com/infiniflow/ragflow/pull/21984
* docs: Documentation Updates and UI Alignment in https://github.com/infiniflow/ragflow/pull/21986
* fix(nlp): add retrieval prune logic and tests in https://github.com/infiniflow/ragflow/pull/21627
* fix: align version catalog test with EE permissions in https://github.com/infiniflow/ragflow/pull/22011
* Fix: Dataset file configuration: switching from "pipeline" to "built-in" also triggers an exclamation mark warning. in https://github.com/infiniflow/ragflow/pull/22010
* Fix: If the title of an agent operator is too long, it overflows beyond the boundaries of the sheet. in https://github.com/infiniflow/ragflow/pull/22013
* fix(web): hide Agent-related content in chat channel connect dialog in https://github.com/infiniflow/ragflow/pull/22015
* Fix: Increase the right-hand margin on the agent share page. in https://github.com/infiniflow/ragflow/pull/22016
* Fix: second sort key for memory messages in https://github.com/infiniflow/ragflow/pull/22004
* Upgrade office_oxide to v0.1.16 and drop temporary caption/table fixes in https://github.com/infiniflow/ragflow/pull/21978
* refa: remove remaining identity arguments in https://github.com/infiniflow/ragflow/pull/22005
* fix(es): return error on item-level failures in metadata bulk write in https://github.com/infiniflow/ragflow/pull/21956
* fix(ingestion): preserve PDF sentences across page boundaries in https://github.com/infiniflow/ragflow/pull/21982
* refactor(ingestion): consolidate duplicated meta-reader helpers into kccommon in https://github.com/infiniflow/ragflow/pull/21983
* Add Somark VerifyOCRConnection in https://github.com/infiniflow/ragflow/pull/21927
* fix(knowledge-compiler): honor node settings and degrade missing vector mapping in https://github.com/infiniflow/ragflow/pull/22026
* fix(web): pass through 413/504 responses without a duplicate error toast in https://github.com/infiniflow/ragflow/pull/22024
* fix(core): enforce consistent name and alias length limits in https://github.com/infiniflow/ragflow/pull/22020
* fix(parser): preserve Office table cell spans in https://github.com/infiniflow/ragflow/pull/22012
* Fix: The model category filter does not change based on the system language, and there is no clear visual indicator to show which item is currently selected. in https://github.com/infiniflow/ragflow/pull/22038
* fix(channels): propagate delivery errors without exposing credentials in https://github.com/infiniflow/ragflow/pull/22033
* fix(parser): keep the paragraphs of a Markdown blockquote apart in https://github.com/infiniflow/ragflow/pull/21347
* Fix: The agent operator name is too long, causing the icon to be compressed. in https://github.com/infiniflow/ragflow/pull/22042
* feat(doc-generator): render markdown and expose html decorations in https://github.com/infiniflow/ragflow/pull/22040
* fix(channels): support WhatsApp gateways through Docker in https://github.com/infiniflow/ragflow/pull/22032
* Refactor: restrict page_size max value 100 in https://github.com/infiniflow/ragflow/pull/22036
* docs: record name column widening in database change log in https://github.com/infiniflow/ragflow/pull/22030
* Feat: Image parsing: DeepDoc is distinguished from other OCR models and is offered as a separate option. in https://github.com/infiniflow/ragflow/pull/22047
* Bump Infinity to v0.7.5 in https://github.com/infiniflow/ragflow/pull/22022
* fix(admin): return every user when the list is unpaged in https://github.com/infiniflow/ragflow/pull/21723
* docs: add tutorial in quickstart in https://github.com/infiniflow/ragflow/pull/22027
* docs：add use cases for common  scenarios in https://github.com/infiniflow/ragflow/pull/22054
* fix(models): support the MinerU 4.1 Tasks API in ParseMinerUV1 in https://github.com/infiniflow/ragflow/pull/21995
* Fix: Align the agent operator title to the left. in https://github.com/infiniflow/ragflow/pull/22051
* fix(pregel): preserve slice types during state reduction in https://github.com/infiniflow/ragflow/pull/22014
* Add RenderVH dispatch hook to ConstructTable for EE V/H tables in https://github.com/infiniflow/ragflow/pull/22055
* fix: seed user rows in tenant service tests in https://github.com/infiniflow/ragflow/pull/22060
* Resolve the comments in https://github.com/infiniflow/ragflow/pull/22059
* fix: restore harness interrupt resume and events in https://github.com/infiniflow/ragflow/pull/22050
* refactor(common): move IngestionLog and ingest-log sink out of stub.go in https://github.com/infiniflow/ragflow/pull/22006
* fix(chat): always conjoin the authorized kb_id filter to SQL retrieval in https://github.com/infiniflow/ragflow/pull/21866
* fix(web): harden rename flows and dialog UX in https://github.com/infiniflow/ragflow/pull/22068
* feat(channels): support agent workflows and isolate startup failures in https://github.com/infiniflow/ragflow/pull/22031
* Revert "fix(web): hide Agent-related content in chat channel connect dialog" in https://github.com/infiniflow/ragflow/pull/22069
* fix(storage): use bounded synchronous MinIO health probes in https://github.com/infiniflow/ragflow/pull/21945
* refactor(ingestion): drop Python/migration-history comments from tree sub-package in https://github.com/infiniflow/ragflow/pull/22008
* fix: harden native analyzer conversions and JSON output in https://github.com/infiniflow/ragflow/pull/22070
* fix: harden agent export, timeout, and artifact handling in https://github.com/infiniflow/ragflow/pull/22037
* fix: clean agent subgraphs and repair frontend requests in https://github.com/infiniflow/ragflow/pull/22048
* fix(pregel): propagate conditional edge and branch errors in https://github.com/infiniflow/ragflow/pull/22074
* fix(web): use secondary buttons for tenant table actions in https://github.com/infiniflow/ragflow/pull/22079
* fix(agent): preserve Markdown headings and lists in DOCX in https://github.com/infiniflow/ragflow/pull/22078
* Docs: Get rid of (optional) in https://github.com/infiniflow/ragflow/pull/22085
* feat(parser): add MiniCPM-OCR as a PDF parser in https://github.com/infiniflow/ragflow/pull/21785
* add more glm models in https://github.com/infiniflow/ragflow/pull/22087
* Provision native libs from versioned user cache (offline CI, drop /opt pre-bake) in https://github.com/infiniflow/ragflow/pull/22023
* Fix: handle Vite preload errors with automatic reload in https://github.com/infiniflow/ragflow/pull/22086
* fix: resolve template, rerank, and migration regressions in https://github.com/infiniflow/ragflow/pull/22083
* fix(agent): preserve nested Markdown lists in PDF exports in https://github.com/infiniflow/ragflow/pull/22084
* fix: scope upload quotas and lock WeCom listener binding in https://github.com/infiniflow/ragflow/pull/22076
* fix: harden OAuth, gateway auth, and provider parsing in https://github.com/infiniflow/ragflow/pull/22072
* Fix: long name error in https://github.com/infiniflow/ragflow/pull/22088
* fix(es): prevent Lucene injection in session_id and enforce dataset scope in DeleteChunks in https://github.com/infiniflow/ragflow/pull/21981
* fix(web): truncate overflowing titles in embedded chat headers in https://github.com/infiniflow/ragflow/pull/22091
* fix: prefix agent channel sessions with the chat channel name in https://github.com/infiniflow/ragflow/pull/22090
* feat(chatchannel): stream Feishu, WeCom and DingTalk replies in https://github.com/infiniflow/ragflow/pull/22041
* fix(channels): truncate Telegram and Discord upstream error bodies to 200 bytes in https://github.com/infiniflow/ragflow/pull/22075
* fix(channels): apply saved agent updates to existing conversations in https://github.com/infiniflow/ragflow/pull/22093
* Revert "Provision native libs from versioned user cache (offline CI, drop /opt pre-bake)" in https://github.com/infiniflow/ragflow/pull/22097
* fix(web): refresh tenant user list after removing a member in https://github.com/infiniflow/ragflow/pull/22096
* fix(test): fix always-true assertions in reranker normalize test in https://github.com/infiniflow/ragflow/pull/22039
* fix(dataset): sync folder rename in same transaction to prevent binding loss in https://github.com/infiniflow/ragflow/pull/22021
* refactor(ingestion): centralize component names and identity checks in https://github.com/infiniflow/ragflow/pull/22081
* fix(deepdoc): preserve missed PDF table rows and merged headers in https://github.com/infiniflow/ragflow/pull/22073
* fix(channels): strip citations from outgoing replies in https://github.com/infiniflow/ragflow/pull/22106
* fix(syncer): retry startup task publication failures in https://github.com/infiniflow/ragflow/pull/22101
* fix: align ChatChannel permission tests in https://github.com/infiniflow/ragflow/pull/22107
* fix(infinity): decode tag_feas on chunk search reads in https://github.com/infiniflow/ragflow/pull/21782
* Release notes 1.0 GA in https://github.com/infiniflow/ragflow/pull/22109
* Docs: Update version references to v1.0.0 in READMEs and docs in https://github.com/infiniflow/ragflow/pull/22108
* update macos runner to macos-15 for arm64 architecture in https://github.com/infiniflow/ragflow/pull/22110
