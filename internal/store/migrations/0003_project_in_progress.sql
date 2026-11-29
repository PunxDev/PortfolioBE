-- Existing projects are treated as finished.
ALTER TABLE projects
    ADD COLUMN in_progress BOOLEAN NOT NULL DEFAULT false;
