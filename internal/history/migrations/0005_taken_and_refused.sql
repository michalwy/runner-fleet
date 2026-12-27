-- What became of VMs: docs/statistics.md. Both are counted since this step was taken, which history_steps knows.
ALTER TABLE vms ADD COLUMN taken timestamptz; -- when the cloud took it back; NULL: it did not, or the VM was gone before this step
-- VMs that a cloud had no capacity for. They never existed, so they are not in vms.
CREATE TABLE refused (
    fleet text NOT NULL,
    vm text NOT NULL,
    profile text NOT NULL,
    variant text,
    cloud text NOT NULL,
    type text NOT NULL,
    zone text NOT NULL,
    spot boolean NOT NULL,
    at timestamptz NOT NULL,
    PRIMARY KEY (fleet, vm)
);
CREATE INDEX refused_at ON refused (fleet, at);
