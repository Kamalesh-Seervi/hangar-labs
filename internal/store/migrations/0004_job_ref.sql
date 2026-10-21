-- 0004: jobs can reference the object they act on, e.g. problem/<id> for an
-- AI investigation, so the dashboard can link a job to its result.

ALTER TABLE jobs ADD COLUMN ref TEXT NOT NULL DEFAULT '';
