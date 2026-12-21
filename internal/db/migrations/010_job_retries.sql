-- Provider outages are counted apart from attempts so they do not use up the
-- short retry budget meant for failures of the job itself.
ALTER TABLE jobs ADD COLUMN transient_attempts INTEGER NOT NULL DEFAULT 0;
