-- What Spot VMs cost at clouds that do not tell their earlier prices: docs/statistics.md. A line for each change, and it holds until the next one.
CREATE TABLE spot_prices (
    fleet text NOT NULL,
    cloud text NOT NULL,
    type text NOT NULL,
    zone text NOT NULL,
    at timestamptz NOT NULL,
    price double precision NOT NULL, -- USD for each hour, as the cloud says it
    PRIMARY KEY (fleet, cloud, type, zone, at)
);
