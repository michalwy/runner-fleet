-- Whether a job outside the fleet ran on the free minutes of its place: docs/elsewhere.md. Then it cost nothing, and the cost of the row, which is that of the
-- price list, is what it saved. Those from before this step did not, as far as anybody knows.
ALTER TABLE elsewhere ADD COLUMN included boolean NOT NULL DEFAULT false;
