-- Jobs of the same repositories that did not run in the fleet.
CREATE TABLE elsewhere (
    fleet      text NOT NULL, -- that looked at them
    id         bigint NOT NULL, -- of the job at GitHub
    repository text NOT NULL,
    workflow   text,
    name       text NOT NULL,
    job        text NOT NULL, -- as in jobs
    url        text NOT NULL,
    place      text NOT NULL,
    machine    text NOT NULL, -- the label
    runner     text NOT NULL,
    result     text NOT NULL,
    ended      timestamptz NOT NULL,
    waited     double precision, -- seconds; NULL if nobody knows it
    ran        double precision,
    cost       double precision, -- USD, with the price at that time
    PRIMARY KEY (fleet, id)
);
CREATE INDEX elsewhere_ended ON elsewhere (fleet, ended);

-- All workflow runs that ended before this time were read.
CREATE TABLE elsewhere_read (
    fleet      text NOT NULL,
    repository text NOT NULL,
    until      timestamptz NOT NULL,
    PRIMARY KEY (fleet, repository)
);
