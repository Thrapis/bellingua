-- Migration 12: the Crowdin string id of a pulled unit. The Crowdin editor
-- names the focused string by this id, so the browser extension can ask for
-- exactly that line instead of guessing from its source text. A side table,
-- so the units table and its hot queries stay as they are; rows go with the unit.

CREATE TABLE unit_crowdin (
    unit_id   INTEGER NOT NULL PRIMARY KEY REFERENCES units (id) ON DELETE CASCADE,
    string_id INTEGER NOT NULL
) WITHOUT ROWID;

CREATE INDEX unit_crowdin_string ON unit_crowdin (string_id);
