-- Sessions created with "stay signed in" live longer than ordinary ones.
ALTER TABLE sessions ADD COLUMN remember INTEGER NOT NULL DEFAULT 0;
