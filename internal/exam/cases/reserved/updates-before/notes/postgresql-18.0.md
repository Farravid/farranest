Release date: 2025-09-25

E.7.1. Overview

PostgreSQL 18 contains many new features and enhancements, including:

- An asynchronous I/O (AIO) subsystem that can improve performance of sequential scans, bitmap heap scans, vacuums, and other operations.

- pg_upgrade now retains optimizer statistics.

- Support for "skip scan" lookups that allow using multicolumn B-tree indexes in more cases.

- uuidv7() function for generating timestamp-ordered UUIDs.

- Virtual generated columns that compute their values during read operations. This is now the default for generated columns.

- OAuth authentication support.

- OLD and NEW support for RETURNING clauses in INSERT, UPDATE, DELETE, and MERGE commands.

- Temporal constraints, or constraints over ranges, for PRIMARY KEY, UNIQUE, and FOREIGN KEY constraints.

The above items and other new features of PostgreSQL 18 are explained in more detail in the sections below.

E.7.2. Migration to Version 18

A dump/restore using pg_dumpall or use of pg_upgrade or logical replication is required for those wishing to migrate data from any previous release. See Section 18.6 for general information on migrating to new major releases.

Version 18 contains a number of changes that may affect compatibility with previous releases. Observe the following incompatibilities:

- Change initdb default to enable data checksums §

Checksums can be disabled with the new initdb option --no-data-checksums. pg_upgrade requires matching cluster checksum settings, so this new option can be useful to upgrade non-checksum old clusters.

- Change time zone abbreviation handling §

The system will now favor the current session's time zone abbreviations before checking the server variable timezone_abbreviations. Previously timezone_abbreviations was checked first.

- Deprecate MD5 password authentication §

Support for MD5 passwords will be removed in a future major version release. CREATE ROLE and ALTER ROLE now emit deprecation warnings when setting MD5 passwords. These warnings can be disabled by setting the md5_password_warnings parameter to off.

- Change VACUUM and ANALYZE to process the inheritance children of a parent §

The previous behavior can be performed by using the new ONLY option.

- Prevent COPY FROM from treating \. as an end-of-file marker when reading CSV files § §

psql will still treat \. as an end-of-file marker when reading CSV files from STDIN. Older psql clients connecting to PostgreSQL 18 servers might experience \copy problems. This release also enforces that \. must appear alone on a line.

- Disallow unlogged partitioned tables §

Previously ALTER TABLE SET [UN]LOGGED did nothing, and the creation of an unlogged partitioned table did not cause its children to be unlogged.

- Execute AFTER triggers as the role that was active when trigger events were queued §

Previously such triggers were run as the role that was active at trigger execution time (e.g., at COMMIT). This is significant for cases where the role is changed between queue time and transaction commit.

- Report RESTRICT foreign key violations with SQLSTATE 23001 (restrict_violation) instead of 23503 (foreign_key_violation) §

- Remove non-functional support for rule privileges in GRANT/REVOKE §

These have been non-functional since PostgreSQL 8.2.

- Remove column pg_backend_memory_contexts.parent §

This is no longer needed since pg_backend_memory_contexts.path was added.

- Change pg_backend_memory_contexts.level and pg_log_backend_memory_contexts() to be one-based § § §

These were previously zero-based.

- Change full text search to use the default collation provider of the cluster to read configuration files and dictionaries, rather than always using libc §

Clusters that default to non-libc collation providers (e.g., ICU, builtin) that behave differently than libc for characters processed by LC_CTYPE could observe changes in behavior of some full-text search functions, as well as the pg_trgm extension. When upgrading such clusters using pg_upgrade, it is recommended to reindex all indexes related to full-text search and pg_trgm after the upgrade.

E.7.3. Changes

Below you will find a detailed account of the changes between PostgreSQL 18 and the previous major release.

E.7.3.1. Server

E.7.3.1.1. Optimizer

- Automatically remove some unnecessary table self-joins §

This optimization can be disabled using server variable enable_self_join_elimination.

- Convert some IN to x = ANY ... for better optimizer statistics §

- Allow transforming OR-clauses to arrays for faster index processing §

- Speed up the processing of INTERSECT, EXCEPT, window aggregates, and view column aliases § § § §

- Allow the keys of SELECT DISTINCT to be internally reordered to avoid sorting §

This optimization can be disabled using enable_distinct_reordering.

- Ignore GROUP BY columns that are functionally dependent on other columns §

If a GROUP BY clause includes all columns of a unique index, as well as other columns of the same table, those other columns are redundant and can be dropped from the grouping. This was already true for non-deferred primary keys.

- Allow some HAVING clauses on GROUPING SETS to be pushed to WHERE clauses § § § §

This allows earlier row filtering. This release also fixes some GROUPING SETS queries that used to return incorrect results.

- Improve row estimates for generate_series() using numeric and timestamp values § §

- Allow the optimizer to use Right Semi Join plans §

Semi-joins are used when needing to find if there is at least one match.

- Allow merge joins to use incremental sorts §

- Improve the efficiency of planning queries accessing many partitions § §

- Allow partitionwise joins in more cases, and reduce its memory usage § §

- Improve cost estimates of partition queries §

- Improve SQL-language function plan caching § §

- Improve handling of disabled optimizer features §

E.7.3.1.2. Indexes

- Allow skip scans of btree indexes § §

This allows multi-column btree indexes to be used in more cases such as when there are no restrictions on the first or early indexed columns (or there are non-equality ones), and there are useful restrictions on later indexed columns.

- Allow non-btree unique indexes to be used as partition keys and in materialized views § §

The index type must still support equality.

- Allow GIN indexes to be created in parallel §

- Allow values to be sorted to speed range-type GiST and btree index builds §

E.7.3.1.3. General Performance

- Add an asynchronous I/O subsystem § § § § § § § § § § §

This feature allows backends to queue multiple read requests, which allows for more efficient sequential scans, bitmap heap scans, vacuums, etc. This is enabled by server variable io_method, with server variables io_combine_limit and io_max_combine_limit added to control it. This also enables effective_io_concurrency and maintenance_io_concurrency values greater than zero for systems without fadvise() support. The new system view pg_aios shows the file handles being used for asynchronous I/O.

- Improve the locking performance of queries that access many relations §

- Improve the performance and reduce memory usage of hash joins and GROUP BY § § § § §

This also improves hash set operations used by EXCEPT, and hash lookups of subplan values.

- Allow normal vacuums to freeze some pages, even though they are all-visible § §

This reduces the overhead of later full-relation freezing. The aggressiveness of this can be controlled by server variable and per-table setting vacuum_max_eager_freeze_failure_rate. Previously vacuum never processed all-visible pages until freezing was required.

- Add server variable vacuum_truncate to control file truncation during VACUUM §

A storage-level parameter with the same name and behavior already existed.

- Increase server variables effective_io_concurrency's and maintenance_io_concurrency's default values to 16 § §

This more accurately reflects modern hardware.

E.7.3.1.4. Monitoring

- Increase the logging granularity of server variable log_connections §

This server variable was previously only boolean, which is still supported.

- Add log_connections option to report the duration of connection stages §

- Add log_line_prefix escape %L to output the local IP address on the server that the client connected to §

- Add server variable log_lock_failures to log lock acquisition failures § §

Specifically it reports SELECT ... NOWAIT lock failures.

- Modify pg_stat_all_tables and its variants to report the time spent in VACUUM, ANALYZE, and their automatic variants §

The new columns are total_vacuum_time, total_autovacuum_time, total_analyze_time, and total_autoanalyze_time.

- Add delay time reporting to VACUUM and ANALYZE § §

This information appears in the server log, the system views pg_stat_progress_vacuum and pg_stat_progress_analyze, and the output of VACUUM and ANALYZE when in VERBOSE mode; tracking must be enabled with the server variable track_cost_delay_timing.

- Add WAL, CPU, and average read statistics output to ANALYZE VERBOSE § §

- Add full WAL buffer count to VACUUM/ANALYZE and autovacuum log output §

- Add per-backend I/O statistics reporting § §

The statistics are accessed via pg_stat_get_backend_io(). Per-backend I/O statistics can be cleared via pg_stat_reset_backend_stats().

- Add pg_stat_io columns to report I/O activity in bytes §

The new columns are read_bytes, write_bytes, and extend_bytes. The op_bytes column, which always equaled BLCKSZ, has been removed.

- Add WAL I/O activity rows to pg_stat_io § § §

This includes WAL receiver activity and a wait event for such writes.

- Change server variable track_wal_io_timing to control tracking WAL timing in pg_stat_io instead of pg_stat_wal §

- Remove read/sync columns from pg_stat_wal § §

This removes columns wal_write, wal_sync, wal_write_time, and wal_sync_time.

- Add function pg_stat_get_backend_wal() to return per-backend WAL statistics §

Per-backend WAL statistics can be cleared via pg_stat_reset_backend_stats().

- Add function pg_ls_summariesdir() to specifically list the contents of PGDATA/pg_wal/summaries §

- Add column pg_stat_checkpointer.num_done to report the number of completed checkpoints §

Columns num_timed and num_requested count both completed and skipped checkpoints.

- Add column pg_stat_checkpointer.slru_written to report SLRU buffers written §

Also, modify the checkpoint server log message to report separate shared buffer and SLRU buffer values.

- Add columns to pg_stat_database to report parallel worker activity §

The new columns are parallel_workers_to_launch and parallel_workers_launched.

- Have query id computation of constant lists consider only the first and last constants § § §

Jumbling is used by pg_stat_statements.

- Adjust query id computations to group together queries using the same relation name §

This is true even if the tables in different schemas have different column names.

- Add column pg_backend_memory_contexts.type to report the type of memory context §

- Add column pg_backend_memory_contexts.path to show memory context parents §

E.7.3.1.5. Privileges

- Add function pg_get_acl() to retrieve database access control details § §

- Add function has_largeobject_privilege() to check large object privileges §

- Allow ALTER DEFAULT PRIVILEGES to define large object default privileges §

- Add predefined role pg_signal_autovacuum_worker §

This allows sending signals to autovacuum workers.

E.7.3.1.6. Server Configuration

- Add support for the OAuth authentication method §

This adds an oauth authentication method to pg_hba.conf, libpq OAuth options, a server variable oauth_validator_libraries to load token validation libraries, and a configure flag --with-libcurl to add the required compile-time libraries.

- Add server variable ssl_tls13_ciphers to allow specification of multiple colon-separated TLSv1.3 cipher suites §

- Change server variable ssl_groups's default to include elliptic curve X25519 §

- Rename server variable ssl_ecdh_curve to ssl_groups and allow multiple colon-separated ECDH curves to be specified §

The previous name still works.

- Make cancel request keys 256 bits § §

This is only possible when the server and client support wire protocol version 3.2, introduced in this release.

- Add server variable autovacuum_worker_slots to specify the maximum number of background workers §

With this variable set, autovacuum_max_workers can be adjusted at runtime up to this maximum without a server restart.

- Allow specification of the fixed number of dead tuples that will trigger an autovacuum §

The server variable is autovacuum_vacuum_max_threshold. Percentages are still used for triggering.

- Change server variable max_files_per_process to limit only files opened by a backend §

Previously files opened by the postmaster were also counted toward this limit.

- Add server variable num_os_semaphores to report the required number of semaphores §

This is useful for operating system configuration.

- Add server variable extension_control_path to specify the location of extension control files § §

E.7.3.1.7. Streaming Replication and Recovery

- Allow inactive replication slots to be automatically invalidated using server variable idle_replication_slot_timeout §

- Add server variable max_active_replication_origins to control the maximum active replication origins §

This was previously controlled by max_replication_slots, but this new setting allows a higher origin count in cases where fewer slots are required.

E.7.3.1.8. Logical Replication

- Allow the values of generated columns to be logically replicated § § § §

If the publication specifies a column list, all specified columns, generated and non-generated, are published. Without a specified column list, publication option publish_generated_columns controls whether generated columns are published. Previously generated columns were not replicated and the subscriber had to compute the values if possible; this is particularly useful for non-PostgreSQL subscribers which lack such a capability.

- Change the default CREATE SUBSCRIPTION streaming option from off to parallel §

- Allow ALTER SUBSCRIPTION to change the replication slot's two-phase commit behavior § §

- Log conflicts while applying logical replication changes § § § § §

Also report in new columns of pg_stat_subscription_stats.

E.7.3.2. Utility Commands

- Allow generated columns to be virtual, and make them the default § § §

Virtual generated columns generate their values when the columns are read, not written. The write behavior can still be specified via the STORED option.

- Add OLD/NEW support to RETURNING in DML queries §

Previously RETURNING only returned new values for INSERT and UPDATE, and old values for DELETE; MERGE would return the appropriate value for the internal query executed. This new syntax allows the RETURNING list of INSERT/UPDATE/DELETE/MERGE to explicitly return old and new values by using the special aliases old and new. These aliases can be renamed to avoid identifier conflicts.

- Allow foreign tables to be created like existing local tables §

The syntax is CREATE FOREIGN TABLE ... LIKE.

- Allow LIKE with nondeterministic collations §

- Allow text position search functions with nondeterministic collations §

These used to generate an error.

- Add builtin collation provider PG_UNICODE_FAST §

This locale supports case mapping, but sorts in code point order, not natural language order.

- Allow VACUUM and ANALYZE to process partitioned tables without processing their children §

This is enabled with the new ONLY option. This is useful since autovacuum does not process partitioned tables, just its children.

- Add functions to modify per-relation and per-column optimizer statistics § § §

The functions are pg_restore_relation_stats(), pg_restore_attribute_stats(), pg_clear_relation_stats(), and pg_clear_attribute_stats().

- Add server variable file_copy_method to control the file copying method §

This controls whether CREATE DATABASE ... STRATEGY=FILE_COPY and ALTER DATABASE ... SET TABLESPACE uses file copy or clone.

E.7.3.2.1. Constraints

- Allow the specification of non-overlapping PRIMARY KEY, UNIQUE, and foreign key constraints § §

This is specified by WITHOUT OVERLAPS for PRIMARY KEY and UNIQUE, and by PERIOD for foreign keys, all applied to the last specified column.

- Allow CHECK and foreign key constraints to be specified as NOT ENFORCED § §

This also adds column pg_constraint.conenforced.

- Require primary/foreign key relationships to use either deterministic collations or the same nondeterministic collations §

The restore of a pg_dump, also used by pg_upgrade, will fail if these requirements are not met; schema changes must be made for these upgrade methods to succeed.

- Store column NOT NULL specifications in pg_constraint (Álvaro Herrera, Bernd Helmle) § §

This allows names to be specified for NOT NULL constraint. This also adds NOT NULL constraints to foreign tables and NOT NULL inheritance control to local tables.

- Allow ALTER TABLE to set the NOT VALID attribute of NOT NULL constraints §

- Allow modification of the inheritability of NOT NULL constraints § §

The syntax is ALTER TABLE ... ALTER CONSTRAINT ... [NO] INHERIT.

- Allow NOT VALID foreign key constraints on partitioned tables §

- Allow dropping of constraints ONLY on partitioned tables (Álvaro Herrera) §

This was previously erroneously prohibited.

E.7.3.2.2. COPY

- Add REJECT_LIMIT to control the number of invalid rows COPY FROM can ignore §

This is available when ON_ERROR = 'ignore'.

- Allow COPY TO to copy rows from populated materialized views §

- Add COPY LOG_VERBOSITY level silent to suppress log output of ignored rows §

This new level suppresses output for discarded input rows when on_error = 'ignore'.

- Disallow COPY FREEZE on foreign tables §

Previously, the COPY worked but the FREEZE was ignored, so disallow this command.

E.7.3.2.3. EXPLAIN

- Automatically include BUFFERS output in EXPLAIN ANALYZE §

- Add full WAL buffer count to EXPLAIN (WAL) output §

- In EXPLAIN ANALYZE, report the number of index lookups used per index scan node §

- Modify EXPLAIN to output fractional row counts § §

- Add memory and disk usage details to Material, Window Aggregate, and common table expression nodes to EXPLAIN output § § § §

- Add details about window function arguments to EXPLAIN output §

- Add Parallel Bitmap Heap Scan worker cache statistics to EXPLAIN ANALYZE §

- Indicate disabled nodes in EXPLAIN ANALYZE output § § §

E.7.3.3. Data Types

- Improve Unicode full case mapping and conversion § §

This adds the ability to do conditional and title case mapping, and case map single characters to multiple characters.

- Allow jsonb null values to be cast to scalar types as NULL §

Previously such casts generated an error.

- Add optional parameter to json{b}_strip_nulls to allow removal of null array elements §

- Add function array_sort() which sorts an array's first dimension §

- Add function array_reverse() which reverses an array's first dimension §

- Add function reverse() to reverse bytea bytes §

- Allow casting between integer types and bytea §

The integer values are stored as bytea two's complement values.

- Update Unicode data to Unicode 16.0.0 §

- Add full text search stemming for Estonian §

- Improve the XML error codes to more closely match the SQL standard §

These errors are reported via SQLSTATE.

E.7.3.4. Functions

- Add function casefold() to allow for more sophisticated case-insensitive matching §

This allows more accurate comparisons, i.e., a character can have multiple upper or lower case equivalents, or upper or lower case conversion changes the number of characters.

- Allow MIN()/MAX() aggregates on arrays and composite types § §

- Add a WEEK option to EXTRACT() §

- Improve the output EXTRACT for negative values §

- Add roman numeral support to to_number() §

This is accessed via the RN pattern.

- Add UUID version 7 generation function uuidv7() §

This UUID value is temporally sortable. Function alias uuidv4() has been added to explicitly generate version 4 UUIDs.

- Add functions crc32() and crc32c() to compute CRC values §

- Add math functions gamma() and lgamma() §

- Allow => syntax for named cursor arguments in PL/pgSQL §

We previously only accepted :=.

- Allow regexp_match[es]()/regexp_like()/regexp_replace()/regexp_count()/regexp_instr()/regexp_substr()/regexp_split_to_table()/regexp_split_to_array() to use named arguments §

E.7.3.5. Libpq

- Add function PQfullProtocolVersion() to report the full, including minor, protocol version number §

- Add libpq connection parameters and environment variables to specify the minimum and maximum acceptable protocol version for connections § §

- Report search_path changes to the client § §

- Add PQtrace() output for all message types, including authentication § § § § §

- Add libpq connection parameter sslkeylogfile which dumps out SSL key material §

This is useful for debugging.

- Modify some libpq function signatures to use int64_t §

These previously used pg_int64, which is now deprecated.

E.7.3.6. psql

- Allow psql to parse, bind, and close named prepared statements § §

This is accomplished with new commands \parse, \bind_named, and \close_prepared.

- Add psql backslash commands to allowing issuance of pipeline queries § § §

The new commands are \startpipeline, \syncpipeline, \sendpipeline, \endpipeline, \flushrequest, \flush, and \getresults.

- Allow adding pipeline status to the psql prompt and add related state variables §

The new prompt character is %P and the new psql variables are PIPELINE_SYNC_COUNT, PIPELINE_COMMAND_COUNT, and PIPELINE_RESULT_COUNT.

- Allow adding the connection service name to the psql prompt or access it via psql variable §

- Add psql option to use expanded mode on all list commands §

Adding backslash suffix x enables this.

- Change psql's \conninfo to use tabular format and include more information (Álvaro Herrera, Maiquel Grassi, Hunaid Sohail) §

- Add function's leakproof indicator to psql's \df+, \do+, \dAo+, and \dC+ outputs §

- Add access method details for partitioned relations in \dP+ §

- Add default_version to the psql \dx extension output §

- Add psql variable WATCH_INTERVAL to set the default \watch wait time §

E.7.3.7. Server Applications

- Change initdb to default to enabling checksums § §

The new initdb option --no-data-checksums disables checksums.

- Add initdb option --no-sync-data-files to avoid syncing heap/index files §

initdb option --no-sync is still available to avoid syncing any files.

- Add vacuumdb option --missing-stats-only to compute only missing optimizer statistics § §

This option can only be run by superusers and can only be used with options --analyze-only and --analyze-in-stages.

- Add pg_combinebackup option -k/--link to enable hard linking §

Only some files can be hard linked. This should not be used if the backups will be used independently.

- Allow pg_verifybackup to verify tar-format backups §

- If pg_rewind's --source-server specifies a database name, use it in --write-recovery-conf output §

- Add pg_resetwal option --char-signedness to change the default char signedness §

E.7.3.7.1. pg_dump/pg_dumpall/pg_restore

- Add pg_dump option --statistics § §

- Add pg_dump and pg_dumpall option --sequence-data to dump sequence data that would normally be excluded § §

- Add pg_dump, pg_dumpall, and pg_restore options --statistics-only, --no-statistics, --no-data, and --no-schema §

- Add option --no-policies to disable row level security policy processing in pg_dump, pg_dumpall, pg_restore §

This is useful for migrating to systems with different policies.

E.7.3.7.2. pg_upgrade

- Allow pg_upgrade to preserve optimizer statistics § § § §

Extended statistics are not preserved. Also add pg_upgrade option --no-statistics to disable statistics preservation.

- Allow pg_upgrade to process database checks in parallel § § § § § § § § § § §

This is controlled by the existing --jobs option.

- Add pg_upgrade option --swap to swap directories rather than copy, clone, or link files §

This mode is potentially the fastest.

- Add pg_upgrade option --set-char-signedness to set the default char signedness of new cluster § §

This is to handle cases where a pre-PostgreSQL 18 cluster's default CPU signedness does not match the new cluster.

E.7.3.7.3. Logical Replication Applications

- Add pg_createsubscriber option --all to create logical replicas for all databases §

- Add pg_createsubscriber option --clean to remove publications § §

- Add pg_createsubscriber option --enable-two-phase to enable prepared transactions §

- Add pg_recvlogical option --enable-failover to specify failover slots §

Also add option --enable-two-phase as a synonym for --two-phase, and deprecate the latter.

- Allow pg_recvlogical --drop-slot to work without --dbname §

E.7.3.8. Source Code

- Separate the loading and running of injection points § §

Injection points can now be created, but not run, via INJECTION_POINT_LOAD(), and such injection points can be run via INJECTION_POINT_CACHED().

- Support runtime arguments in injection points §

- Allow inline injection point test code with IS_INJECTION_POINT_ATTACHED() §

- Improve the performance of processing long JSON strings using SIMD §

- Speed up CRC32C calculations using x86 AVX-512 instructions §

- Add ARM Neon and SVE CPU intrinsics for popcount (integer bit counting) § §

- Improve the speed of numeric multiplication and division § § § §

- Add configure option --with-libnuma to enable NUMA awareness § § §

The function pg_numa_available() reports on NUMA awareness, and system views pg_shmem_allocations_numa and pg_buffercache_numa which report on shared memory distribution across NUMA nodes.

- Add TOAST table to pg_index to allow for very large expression indexes §

- Remove column pg_attribute.attcacheoff §

- Add column pg_class.relallfrozen §

- Add amgettreeheight, amconsistentequality, and amconsistentordering to the index access method API § §

- Add GiST support function stratnum() §

- Record the default CPU signedness of char in pg_controldata §

- Add support for Python "Limited API" in PL/Python § §

This helps prevent problems caused by Python 3.x version mismatches.

- Change the minimum supported Python version to 3.6.8 §

- Remove support for OpenSSL versions older than 1.1.1 § §

- If LLVM is enabled, require version 14 or later §

- Add macro PG_MODULE_MAGIC_EXT to allow extensions to report their name and version §

This information can be access via the new function pg_get_loaded_modules().

- Document that SPI_connect()/SPI_connect_ext() always returns success §

Errors are always reported via ereport().

- Add documentation section about API and ABI compatibility §

- Remove the experimental designation of Meson builds on Windows §

- Remove configure options --disable-spinlocks and --disable-atomics § §

Thirty-two-bit atomic operations are now required.

- Remove support for the HPPA/PA-RISC architecture §

E.7.3.9. Additional Modules

- Add extension pg_logicalinspect to inspect logical snapshots §

- Add extension pg_overexplain which adds debug details to EXPLAIN output §

- Add output columns to postgres_fdw_get_connections() § § § §

New output column used_in_xact indicates if the foreign data wrapper is being used by a current transaction, closed indicates if it is closed, user_name indicates the user name, and remote_backend_pid indicates the remote backend process identifier.

- Allow SCRAM authentication from the client to be passed to postgres_fdw servers §

This avoids storing postgres_fdw authentication information in the database, and is enabled with the postgres_fdw use_scram_passthrough connection option. libpq uses new connection parameters scram_client_key and scram_server_key.

- Allow SCRAM authentication from the client to be passed to dblink servers §

- Add on_error and log_verbosity options to file_fdw §

These control how file_fdw handles and reports invalid file rows.

- Add reject_limit to control the number of invalid rows file_fdw can ignore §

This is active when ON_ERROR = 'ignore'.

- Add configurable variable min_password_length to passwordcheck §

This controls the minimum password length.

- Have pgbench report the number of failed, retried, or skipped transactions in per-script reports §

- Add isn server variable weak to control invalid check digit acceptance §

This was previously only controlled by function isn_weak().

- Allow values to be sorted to speed btree_gist index builds §

- Add amcheck check function gin_index_check() to verify GIN indexes §

- Add functions pg_buffercache_evict_relation() and pg_buffercache_evict_all() to evict unpinned shared buffers §

The existing function pg_buffercache_evict() now returns the buffer flush status.

- Allow extensions to install custom EXPLAIN options § § §

- Allow extensions to use the server's cumulative statistics API § §

E.7.3.9.1. pg_stat_statements

- Allow the queries of CREATE TABLE AS and DECLARE to be tracked by pg_stat_statements §

They are also now assigned query ids.

- Allow the parameterization of SET values in pg_stat_statements §

This reduces the bloat caused by SET statements with differing constants.

- Add pg_stat_statements columns to report parallel activity §

The new columns are parallel_workers_to_launch and parallel_workers_launched.

- Add pg_stat_statements.wal_buffers_full to report full WAL buffers §

E.7.3.9.2. pgcrypto

- Add pgcrypto algorithms sha256crypt and sha512crypt §

- Add CFB mode to pgcrypto encryption and decryption §

- Add function fips_mode() to report the server's FIPS mode §

- Add pgcrypto server variable builtin_crypto_enabled to allow disabling builtin non-FIPS mode cryptographic functions §

This is useful for guaranteeing FIPS mode behavior.

E.7.4. Acknowledgments
