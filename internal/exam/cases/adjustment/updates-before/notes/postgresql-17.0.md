Release date: 2024-09-26

E.13.1. Overview

PostgreSQL 17 contains many new features and enhancements, including:

- New memory management system for VACUUM, which reduces memory consumption and can improve overall vacuuming performance.

- New SQL/JSON capabilities, including constructors, identity functions, and the JSON_TABLE() function, which converts JSON data into a table representation.

- Various query performance improvements, including for sequential reads using streaming I/O, write throughput under high concurrency, and searches over multiple values in a btree index.

- Logical replication enhancements, including:

- Failover control

- pg_createsubscriber, a utility that creates logical replicas from physical standbys

- pg_upgrade now preserves logical replication slots on publishers and full subscription state on subscribers. This will allow upgrades to future major versions to continue logical replication without requiring copy to resynchronize.

- New client-side connection option, sslnegotiation=direct, that performs a direct TLS handshake to avoid a round-trip negotiation.

- pg_basebackup now supports incremental backup.

- COPY adds a new option, ON_ERROR ignore, that allows a copy operation to continue in the event of an error.

The above items and other new features of PostgreSQL 17 are explained in more detail in the sections below.

E.13.2. Migration to Version 17

A dump/restore using pg_dumpall or use of pg_upgrade or logical replication is required for those wishing to migrate data from any previous release. See Section 18.6 for general information on migrating to new major releases.

Version 17 contains a number of changes that may affect compatibility with previous releases. Observe the following incompatibilities:

- Change functions to use a safe search_path during maintenance operations § §

This prevents maintenance operations from performing unsafe access. Functions used by expression indexes and materialized views that need to reference non-default schemas must specify a search path during function creation.

- Restrict ago to only appear at the end in interval values § §

Also, prevent empty interval units from appearing multiple times.

- Remove server variable old_snapshot_threshold §

This variable allowed vacuum to remove rows that potentially could be still visible to running transactions, causing "snapshot too old" errors later if accessed. This feature might be re-added to PostgreSQL later if an improved implementation is found.

- Change SET SESSION AUTHORIZATION handling of the initial session user's superuser status §

The new behavior is based on the session user's superuser status at the time the SET SESSION AUTHORIZATION command is issued, rather than their superuser status at connection time.

- Remove feature which simulated per-database users §

The feature, db_user_namespace, was rarely used.

- Remove adminpack contrib extension §

This was used by now end-of-life pgAdmin III.

- Remove wal_sync_method value fsync_writethrough on Windows §

This value was the same as fsync on Windows.

- Change file boundary handling of two WAL file name functions §

The functions pg_walfile_name() and pg_walfile_name_offset() used to report the previous LSN segment number when the LSN was on a file segment boundary; it now returns the current LSN segment.

- Remove server variable trace_recovery_messages since it is no longer needed §

- Remove information schema column element_types.domain_default §

- Change pgrowlocks lock mode output labels §

- Remove buffers_backend and buffers_backend_fsync from pg_stat_bgwriter §

These fields are considered redundant to similar columns in pg_stat_io.

- Rename I/O block read/write timing statistics columns of pg_stat_statements §

This renames blk_read_time to shared_blk_read_time, and blk_write_time to shared_blk_write_time.

- Change pg_attribute.attstattarget and pg_statistic_ext.stxstattarget to represent the default statistics target as NULL § §

- Rename pg_collation.colliculocale to colllocale and pg_database.daticulocale to datlocale §

- Rename pg_stat_progress_vacuum column max_dead_tuples to max_dead_tuple_bytes, rename num_dead_tuples to num_dead_item_ids, and add dead_tuple_bytes § §

- Rename SLRU columns in system view pg_stat_slru §

The column names accepted by pg_stat_reset_slru() are also changed.

E.13.3. Changes

Below you will find a detailed account of the changes between PostgreSQL 17 and the previous major release.

E.13.3.1. Server

E.13.3.1.1. Optimizer

- Allow the optimizer to improve CTE plans by considering the statistics and sort order of columns referenced in earlier row output clauses § §

- Improve optimization of IS NOT NULL and IS NULL query restrictions § §

Remove IS NOT NULL restrictions from queries on NOT NULL columns and eliminate scans on NOT NULL columns if IS NULL is specified.

- Allow partition pruning on boolean columns on IS [NOT] UNKNOWN conditionals §

- Improve optimization of range values when using containment operators <@ and @> §

- Allow correlated IN subqueries to be transformed into joins §

- Improve optimization of the LIMIT clause on partitioned tables, inheritance parents, and UNION ALL queries §

- Allow query nodes to be run in parallel in more cases §

- Allow GROUP BY columns to be internally ordered to match ORDER BY §

This can be disabled using server variable enable_group_by_reordering.

- Allow UNION (without ALL) to use MergeAppend §

- Fix MergeAppend plans to more accurately compute the number of rows that need to be sorted §

- Allow GiST and SP-GiST indexes to be part of incremental sorts §

This is particularly useful for ORDER BY clauses where the first column has a GiST and SP-GiST index, and other columns do not.

- Add columns to pg_stats to report range-type histogram information §

E.13.3.1.2. Indexes

- Allow btree indexes to more efficiently find a set of values, such as those supplied by IN clauses using constants §

- Allow BRIN indexes to be created using parallel workers §

E.13.3.1.3. General Performance

- Allow vacuum to more efficiently remove and freeze tuples §

WAL traffic caused by vacuum is also more compact.

- Allow vacuum to more efficiently store tuple references § § § §

Additionally, vacuum is no longer silently limited to one gigabyte of memory when maintenance_work_mem or autovacuum_work_mem are higher.

- Optimize vacuuming of relations with no indexes §

- Increase default vacuum_buffer_usage_limit to 2MB §

- Improve performance when checking roles with many memberships §

- Improve performance of heavily-contended WAL writes §

- Improve performance when transferring large blocks of data to a client §

- Allow the grouping of file system reads with the new system variable io_combine_limit § § §

E.13.3.1.4. Monitoring

- Create system view pg_stat_checkpointer § § §

Relevant columns have been removed from pg_stat_bgwriter and added to this new system view.

- Improve control over resetting statistics § § §

Allow pg_stat_reset_shared() (with no arguments) and pg_stat_reset_shared to reset all shared statistics. Allow pg_stat_reset_shared('slru') and pg_stat_reset_slru() (with no arguments) to reset SLRU statistics, which was already possible with pg_stat_reset_slru.

- Add log messages related to WAL recovery from backups §

- Add log_connections log line for trust connections §

- Add log message to report walsender acquisition and release of replication slots §

This is enabled by the server variable log_replication_commands.

- Add system view pg_wait_events that reports wait event types §

This is useful for adding descriptions to wait events reported in pg_stat_activity.

- Add wait events for checkpoint delays §

- Allow vacuum to report the progress of index processing §

This appears in system view pg_stat_progress_vacuum columns indexes_total and indexes_processed.

E.13.3.1.5. Privileges

- Allow granting the right to perform maintenance operations §

The permission can be granted on a per-table basis using the MAINTAIN privilege and on a per-role basis via the pg_maintain predefined role. Permitted operations are VACUUM, ANALYZE, REINDEX, REFRESH MATERIALIZED VIEW, CLUSTER, and LOCK TABLE.

- Allow roles with pg_monitor membership to execute pg_current_logfile() §

E.13.3.1.6. Server Configuration

- Add system variable allow_alter_system to disallow ALTER SYSTEM §

- Allow ALTER SYSTEM to set unrecognized custom server variables §

This is also possible with GRANT ON PARAMETER.

- Add server variable transaction_timeout to restrict the duration of transactions § § §

- Add a builtin platform-independent collation provider § § § §

This supports C and C.UTF-8 collations.

- Add server variable huge_pages_status to report the use of huge pages by Postgres §

This is useful when huge_pages is set to try.

- Add server variable to disable event triggers §

The setting, event_triggers, allows for the temporary disabling of event triggers for debugging.

- Allow the SLRU cache sizes to be configured §

The new server variables are commit_timestamp_buffers, multixact_member_buffers, multixact_offset_buffers, notify_buffers, serializable_buffers, subtransaction_buffers, and transaction_buffers. commit_timestamp_buffers, transaction_buffers, and subtransaction_buffers scale up automatically with shared_buffers.

E.13.3.1.7. Streaming Replication and Recovery

- Add support for incremental file system backup § §

Incremental backups can be created using pg_basebackup's new --incremental option. The new application pg_combinebackup allows manipulation of base and incremental file system backups.

- Allow the creation of WAL summarization files § § § §

These files record the block numbers that have changed within an LSN range and are useful for incremental file system backups. This is controlled by the server variables summarize_wal and wal_summary_keep_time, and introspected with pg_available_wal_summaries(), pg_wal_summary_contents(), and pg_get_wal_summarizer_state().

- Add the system identifier to file system backup manifest files §

This helps detect invalid WAL usage.

- Allow connection string value dbname to be written when pg_basebackup writes connection information to postgresql.auto.conf §

- Add column pg_replication_slots.invalidation_reason to report the reason for invalid slots § §

- Add column pg_replication_slots.inactive_since to report slot inactivity duration § § §

- Add function pg_sync_replication_slots() to synchronize logical replication slots § §

- Add the failover property to the replication protocol §

E.13.3.1.8. Logical Replication

- Add application pg_createsubscriber to create a logical replica from a physical standby server §

- Have pg_upgrade migrate valid logical slots and subscriptions § §

This allows logical replication to continue quickly after the upgrade. This only works for old PostgreSQL clusters that are version 17 or later.

- Enable the failover of logical slots §

This is controlled by an optional fifth argument to pg_create_logical_replication_slot().

- Add server variable sync_replication_slots to enable failover logical slot synchronization § §

- Add logical replication failover control to CREATE/ALTER SUBSCRIPTION § §

- Allow the application of logical replication changes to use hash indexes on the subscriber §

Previously only btree indexes could be used for this purpose.

- Improve logical decoding performance in cases where there are many subtransactions §

- Restart apply workers if subscription owner's superuser privileges are revoked §

This forces reauthentication.

- Add flush option to pg_logical_emit_message() §

This makes the message durable.

- Allow specification of physical standbys that must be synchronized before they are visible to subscribers § §

The new server variable is synchronized_standby_slots.

- Add worker type column to pg_stat_subscription §

E.13.3.2. Utility Commands

- Add new COPY option ON_ERROR ignore to discard error rows § § § §

The default behavior is ON_ERROR stop.

- Add new COPY option LOG_VERBOSITY which reports COPY FROM ignored error rows §

- Allow COPY FROM to report the number of skipped rows during processing §

This appears in system view column pg_stat_progress_copy.tuples_skipped.

- In COPY FROM, allow easy specification that all columns should be forced null or not null §

- Allow partitioned tables to have identity columns §

- Allow exclusion constraints on partitioned tables §

As long as exclusion constraints compare partition key columns for equality, other columns can use exclusion constraint-specific comparisons.

- Add clearer ALTER TABLE method to set a column to the default statistics target §

The new syntax is ALTER TABLE ... SET STATISTICS DEFAULT; using SET STATISTICS -1 is still supported.

- Allow ALTER TABLE to change a column's generation expression §

The syntax is ALTER TABLE ... ALTER COLUMN ... SET EXPRESSION.

- Allow specification of table access methods on partitioned tables § §

- Add DEFAULT setting for ALTER TABLE .. SET ACCESS METHOD §

- Add support for event triggers that fire at connection time §

- Add event trigger support for REINDEX §

- Allow parenthesized syntax for CLUSTER options if a table name is not specified §

E.13.3.2.1. EXPLAIN

- Allow EXPLAIN to report optimizer memory usage §

The option is called MEMORY.

- Add EXPLAIN option SERIALIZE to report the cost of converting data for network transmission §

- Add local I/O block read/write timing statistics to EXPLAIN's BUFFERS output §

- Improve EXPLAIN's display of SubPlan nodes and output parameters §

- Add JIT deform_counter details to EXPLAIN §

E.13.3.3. Data Types

- Allow the interval data type to support +/-infinity values §

- Allow the use of an ENUM added via ALTER TYPE if the type was created in the same transaction §

This was previously disallowed.

E.13.3.4. MERGE

- Allow MERGE to modify updatable views §

- Add WHEN NOT MATCHED BY SOURCE to MERGE §

WHEN NOT MATCHED on target rows was already supported.

- Allow MERGE to use the RETURNING clause §

The new RETURNING function merge_action() reports on the DML that generated the row.

E.13.3.5. Functions

- Add function JSON_TABLE() to convert JSON data to a table representation § §

This function can be used in the FROM clause of SELECT queries as a tuple source.

- Add SQL/JSON constructor functions JSON(), JSON_SCALAR(), and JSON_SERIALIZE() §

- Add SQL/JSON query functions JSON_EXISTS(), JSON_QUERY(), and JSON_VALUE() § § § § §

- Add jsonpath methods to convert JSON values to other JSON data types §

The jsonpath methods are .bigint(), .boolean(), .date(), .decimal([precision [, scale]]), .integer(), .number(), .string(), .time(), .time_tz(), .timestamp(), and .timestamp_tz().

- Add to_timestamp() time zone format specifiers §

TZ accepts time zone abbreviations or numeric offsets, while OF accepts only numeric offsets.

- Allow the session time zone to be specified by AT LOCAL §

This is useful when converting adding and removing time zones from time stamps values, rather than specifying the literal session time zone.

- Add functions uuid_extract_timestamp() and uuid_extract_version() to return UUID information §

- Add functions to generate random numbers in a specified range §

The functions are random(min, max) and they take values of type integer, bigint, and numeric.

- Add functions to convert integers to binary and octal strings §

The functions are to_bin() and to_oct().

- Add Unicode informational functions §

Function unicode_version() returns the Unicode version, icu_unicode_version() returns the ICU version, and unicode_assigned() returns if the characters are assigned Unicode codepoints.

- Add function xmltext() to convert text to a single XML text node §

- Add function to_regtypemod() to return the type modifier of a type specification §

- Add pg_basetype() function to return a domain's base type §

- Add function pg_column_toast_chunk_id() to return a value's TOAST identifier §

This returns NULL if the value is not stored in TOAST.

E.13.3.6. PL/pgSQL

- Allow plpgsql %TYPE and %ROWTYPE specifications to represent arrays of non-array types §

- Allow plpgsql %TYPE specification to reference composite column §

E.13.3.7. libpq

- Add libpq function to change role passwords §

The new function, PQchangePassword(), hashes the new password before sending it to the server.

- Add libpq functions to close portals and prepared statements §

The functions are PQclosePrepared(), PQclosePortal(), PQsendClosePrepared(), and PQsendClosePortal().

- Add libpq API which allows for blocking and non-blocking cancel requests, with encryption if already in use §

Previously only blocking, unencrypted cancel requests were supported.

- Add libpq function PQsocketPoll() to allow polling of network sockets § §

- Add libpq function PQsendPipelineSync() to send a pipeline synchronization point §

This is similar to PQpipelineSync() but it does not flush to the server unless the size threshold of the output buffer is reached.

- Add libpq function PQsetChunkedRowsMode() to allow retrieval of results in chunks §

- Allow TLS connections without requiring a network round-trip negotiation § § § § § § § §

This is enabled with the client-side option sslnegotiation=direct, requires ALPN, and only works on PostgreSQL 17 and later servers.

E.13.3.8. psql

- Improve psql display of default and empty privileges §

Command \dp now displays (none) for empty privileges; default still displays as empty.

- Have backslash commands honor \pset null §

Previously \pset null was ignored.

- Allow psql's \watch to stop after a minimum number of rows returned §

The parameter is min_rows.

- Allow psql connection attempts to be canceled with control-C §

- Allow psql to honor FETCH_COUNT for non-SELECT queries §

- Improve psql tab completion § § § § § § § §

E.13.3.9. Server Applications

- Add application pg_walsummary to dump WAL summary files §

- Allow pg_dump's large objects to be restorable in batches §

This allows the restoration of many large objects to avoid transaction limits and to be restored in parallel.

- Add pg_dump option --exclude-extension §

- Allow pg_dump, pg_dumpall, and pg_restore to specify include/exclude objects in a file §

The option is called --filter.

- Add the --sync-method parameter to several client applications §

The applications are initdb, pg_basebackup, pg_checksums, pg_dump, pg_rewind, and pg_upgrade.

- Add pg_restore option --transaction-size to allow object restores in transaction batches §

This allows the performance benefits of transaction batches without the problems of excessively large transaction blocks.

- Change pgbench debug mode option from -d to --debug §

Option -d is now used for the database name, and the new --dbname option can be used as well.

- Add pgbench option --exit-on-abort to exit after any client aborts §

- Add pgbench command \syncpipeline to allow sending of sync messages §

- Allow pg_archivecleanup to remove backup history files §

The option is --clean-backup-history.

- Add some long options to pg_archivecleanup §

The long options are --debug, --dry-run, and --strip-extension.

- Allow pg_basebackup and pg_receivewal to use dbname in their connection specification §

This is useful for connection poolers that are sensitive to the database name.

- Add pg_upgrade option --copy-file-range §

This is supported on Linux and FreeBSD.

- Allow reindexdb --index to process indexes from different tables in parallel §

- Allow reindexdb, vacuumdb, and clusterdb to process objects in all databases matching a pattern § § §

The new option --all controls this behavior.

E.13.3.10. Source Code

- Remove support for OpenSSL 1.0.1 §

- Allow tests to pass in OpenSSL FIPS mode § §

- Use CPU AVX-512 instructions for bit counting § §

- Require LLVM version 10 or later §

- Use native CRC instructions on 64-bit LoongArch CPUs §

- Remove AIX support §

- Remove the Microsoft Visual Studio-specific PostgreSQL build option §

Meson is now the only available method for Visual Studio builds.

- Remove configure option --disable-thread-safety § §

We now assume all supported platforms have sufficient thread support.

- Remove configure option --with-CC §

Setting the CC environment variable is now the only supported method for specifying the compiler.

- User-defined data type receive functions will no longer receive their data null-terminated §

- Add incremental JSON parser for use with huge JSON documents §

- Convert top-level README file to Markdown §

- Remove no longer needed top-level INSTALL file §

- Remove make's distprep option §

- Add make support for Android shared libraries §

- Add backend support for injection points § § § §

This is used for server debugging and they must be enabled at server compile time.

- Add dynamic shared memory registry §

This allows shared libraries which are not initialized at startup to coordinate dynamic shared memory access.

- Fix emit_log_hook to use the same time value as other log records for the same query §

- Improve documentation for using jsonpath for predicate checks §

E.13.3.11. Additional Modules

- Allow joins with non-join qualifications to be pushed down to foreign servers and custom scans §

Foreign data wrappers and custom scans will need to be modified to handle these cases.

- Allow pushdown of EXISTS and IN subqueries to postgres_fdw foreign servers §

- Increase the default foreign data wrapper tuple cost § §

This value is used by the optimizer.

- Allow dblink database operations to be interrupted §

- Allow the creation of hash indexes on ltree columns §

This also enables hash join and hash aggregation on ltree columns.

- Allow unaccent character translation rules to contain whitespace and quotes §

The syntax for the unaccent.rules file has changed.

- Allow amcheck to check for unique constraint violations using new option --checkunique §

- Allow citext tests to pass in OpenSSL FIPS mode §

- Allow pgcrypto tests to pass in OpenSSL FIPS mode §

- Remove some unused SPI macros §

- Allow ALTER OPERATOR to set more optimization attributes §

This is useful for extensions.

- Allow extensions to define custom wait events § § § §

Custom wait events have been added to postgres_fdw and dblink.

- Add pg_buffercache function pg_buffercache_evict() to allow shared buffer eviction §

This is useful for testing.

E.13.3.11.1. pg_stat_statements

- Replace CALL parameters in pg_stat_statements with placeholders §

- Replace savepoint names stored in pg_stat_statements with placeholders §

This greatly reduces the number of entries needed to record SAVEPOINT, RELEASE SAVEPOINT, and ROLLBACK TO SAVEPOINT commands.

- Replace the two-phase commit GIDs stored in pg_stat_statements with placeholders §

This greatly reduces the number of entries needed to record PREPARE TRANSACTION, COMMIT PREPARED, and ROLLBACK PREPARED.

- Track DEALLOCATE in pg_stat_statements §

DEALLOCATE names are stored in pg_stat_statements as placeholders.

- Add local I/O block read/write timing statistics columns of pg_stat_statements § §

The new columns are local_blk_read_time and local_blk_write_time.

- Add JIT deform_counter details to pg_stat_statements §

- Add optional fourth argument (minmax_only) to pg_stat_statements_reset() to allow for the resetting of only min/max statistics §

This argument defaults to false.

- Add pg_stat_statements columns stats_since and minmax_stats_since to track entry creation time and last min/max reset time §

E.13.4. Acknowledgments
