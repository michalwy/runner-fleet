-- Every version of the controller runs this at its start, so it only ever adds. An older controller may work with a newer schema.
CREATE TABLE IF NOT EXISTS jobs (
    fleet      text NOT NULL,
    runner     text NOT NULL, -- only this job had it
    vm         text NOT NULL,
    repository text NOT NULL,
    workflow   text,
    name       text NOT NULL,
    job        text NOT NULL, -- the name without the number of a part, such as (1/4)
    url        text NOT NULL,
    profile    text NOT NULL,
    cloud      text,
    result     text NOT NULL,
    ended      timestamptz NOT NULL,
    waited     double precision, -- seconds; NULL if nobody knows it
    ran        double precision,
    lost       boolean NOT NULL,
    repeated   boolean NOT NULL,
    given_up   boolean NOT NULL,
    PRIMARY KEY (fleet, runner)
);
CREATE INDEX IF NOT EXISTS jobs_ended ON jobs (fleet, ended);

CREATE TABLE IF NOT EXISTS vms (
    fleet    text NOT NULL,
    name     text NOT NULL,
    profile  text NOT NULL,
    variant  text,
    cloud    text NOT NULL,
    type     text NOT NULL,
    zone     text NOT NULL,
    spot     boolean NOT NULL,
    slots    integer NOT NULL,
    price    double precision, -- USD for each hour, with everything
    job_time double precision, -- as the configuration had it
    created  timestamptz NOT NULL,
    seen     timestamptz NOT NULL, -- the last time that it existed
    PRIMARY KEY (fleet, name)
);
CREATE INDEX IF NOT EXISTS vms_seen ON vms (fleet, seen);
