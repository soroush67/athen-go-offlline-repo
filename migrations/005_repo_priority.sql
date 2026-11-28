-- add priority ordering to repositories
ALTER TABLE repositories ADD COLUMN IF NOT EXISTS priority INT NOT NULL DEFAULT 0;
-- update existing rows so they keep insertion order
UPDATE repositories SET priority = id;
