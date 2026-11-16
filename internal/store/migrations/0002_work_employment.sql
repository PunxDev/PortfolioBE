-- Existing entries become full-time roles at non-startups.
ALTER TABLE work_history
    ADD COLUMN employment_type TEXT NOT NULL DEFAULT 'full_time'
        CHECK (employment_type IN ('full_time', 'part_time')),
    ADD COLUMN startup BOOLEAN NOT NULL DEFAULT false;
