-- An optional link for each skill, such as the language's website. Empty means none.
ALTER TABLE skills
    ADD COLUMN url TEXT NOT NULL DEFAULT '';
