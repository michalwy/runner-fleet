-- Whether a job outside the fleet cost nothing, whatever the price: GitHub's standard runners are free in a public repository. NULL: nobody has looked, as
-- before this step. The cost of such a row is that of the price list.
ALTER TABLE elsewhere ADD COLUMN free boolean;
