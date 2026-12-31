-- What workflow runs were told about where their jobs run: docs/route.md. jobs is a list of status.Sent.
CREATE TABLE answers (
    fleet text NOT NULL,
    url text NOT NULL,
    at timestamptz NOT NULL,
    jobs jsonb NOT NULL,
    PRIMARY KEY (fleet, url, at)
);
CREATE INDEX answers_at ON answers (fleet, at);
