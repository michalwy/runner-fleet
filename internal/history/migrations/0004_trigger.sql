-- What the workflow run of a job was for: docs/watching.md. NULL: GitHub did not say it, or it was saved before this step.
ALTER TABLE jobs ADD COLUMN event text, ADD COLUMN branch text, ADD COLUMN pull_request integer;
ALTER TABLE elsewhere ADD COLUMN event text, ADD COLUMN branch text, ADD COLUMN pull_request integer;
