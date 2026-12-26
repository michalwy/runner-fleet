-- What a controller with step 1 wrote: a job with everything, and one of which only GitHub knew.
INSERT INTO vms (fleet, name, profile, variant, cloud, type, zone, spot, slots, price, job_time, created, seen) VALUES
    ('example', 'example-1', 'fleet', 'cheap', 'google', 'slow-8', 'europe-west1-b', true, 2, 1, 1, '2026-11-30 10:00Z', '2026-11-30 12:00Z');
INSERT INTO jobs (fleet, runner, vm, repository, workflow, name, job, url, profile, cloud, result, ended, waited, ran, lost, repeated, given_up) VALUES
    ('example', 'example-1-ab', 'example-1', 'example/app', 'CI', 'test (1/2)', 'test', 'https://github.com/example/app/actions/runs/1', 'fleet', 'google', 'succeeded', '2026-11-30 11:30Z', 20, 3600, false, false, false),
    ('example', 'example-0-cd', 'example-0', 'example/app', NULL, 'lint', 'lint', 'https://github.com/example/app/actions/runs/2', 'fleet', NULL, 'failed', '2026-11-29 11:30Z', NULL, NULL, false, false, false);
