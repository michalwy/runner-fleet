-- What a job used: docs/statistics.md. NULL: its VM did not say it, as with an image from before this step.
ALTER TABLE jobs
    ADD COLUMN cpu double precision, -- seconds of all processors together
    ADD COLUMN cpu_wait double precision, -- seconds in which something waited for a processor
    ADD COLUMN memory bigint, -- the most that the kernel could not take back, in bytes: processes and files in memory at the same moment
    ADD COLUMN memory_processes bigint,
    ADD COLUMN memory_files bigint,
    ADD COLUMN memory_with_cache bigint,
    ADD COLUMN disk_written bigint; -- bytes
