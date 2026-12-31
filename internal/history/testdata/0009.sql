-- What a controller with step 9 wrote: answers of the route job.
INSERT INTO vms (fleet, name, profile, variant, cloud, type, zone, spot, slots, price, job_time, created, seen) VALUES
    ('example', 'example-1', 'fleet', 'cheap', 'google', 'slow-8', 'europe-west1-b', true, 2, 1, 1, '2026-11-30 10:00Z', '2026-11-30 12:00Z');
INSERT INTO jobs (fleet, runner, vm, repository, workflow, name, job, url, profile, cloud, result, ended, waited, ran, lost, repeated, given_up, event, branch, pull_request) VALUES
    ('example', 'example-1-ab', 'example-1', 'example/app', 'CI', 'test (1/2)', 'test', 'https://github.com/example/app/actions/runs/1', 'fleet', 'google', 'succeeded', '2026-11-30 11:30Z', 20, 3600, false, false, false, 'pull_request', 'fix', 12),
    ('example', 'example-0-cd', 'example-0', 'example/app', NULL, 'lint', 'lint', 'https://github.com/example/app/actions/runs/2', 'fleet', NULL, 'failed', '2026-11-29 11:30Z', NULL, NULL, false, false, false, NULL, NULL, NULL);
INSERT INTO elsewhere (fleet, id, repository, workflow, name, job, url, place, machine, runner, result, ended, waited, ran, cost, free, event, branch, pull_request) VALUES
    ('example', 7, 'example/app', 'CI', 'docs', 'docs', 'https://github.com/example/app/actions/runs/1', 'GitHub', 'ubuntu-24.04', 'GitHub Actions 1', 'succeeded', '2026-11-30 11:30Z', 5, 61, NULL, true, 'push', 'main', NULL);
INSERT INTO elsewhere_read (fleet, repository, until) VALUES ('example', 'example/app', '2026-11-30 11:40Z');
UPDATE vms SET taken = '2026-11-30 11:55Z' WHERE name = 'example-1';
INSERT INTO refused (fleet, vm, profile, variant, cloud, type, zone, spot, at) VALUES ('example', 'example-3', 'fleet', 'cheap', 'google', 'slow-8', 'europe-west1-b', true, '2026-11-30 09:59Z');
INSERT INTO spot_prices (fleet, cloud, type, zone, at, price) VALUES ('example', 'verda', 'slow-8', 'FIN-01', '2026-11-29 09:00Z', 0.1), ('example', 'verda', 'slow-8', 'FIN-01', '2026-11-30 09:00Z', 0.2);
UPDATE jobs SET cpu = 5400, cpu_wait = 60, memory = 3000000000, memory_processes = 2500000000, memory_files = 1000000000, memory_with_cache = 6000000000, disk_written = 4000000 WHERE runner = 'example-1-ab';
INSERT INTO elsewhere (fleet, id, repository, workflow, name, job, url, place, machine, runner, result, ended, waited, ran, cost, free, included) VALUES
    ('example', 8, 'example/app', 'CI', 'links', 'links', 'https://github.com/example/app/actions/runs/1', 'Example', 'example-2', 'x1', 'succeeded', '2026-11-30 11:20Z', 5, 61, 0.002, false, true);
INSERT INTO answers (fleet, url, at, jobs) VALUES ('example', 'https://github.com/example/app/actions/runs/1', '2026-11-30 10:00Z', '[{"name": "docs", "kind": "test", "place": "GitHub", "label": "ubuntu-24.04", "jobs": 1}]');
