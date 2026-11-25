-- Migration 13: the last push of a unit's translation to Crowdin (the editor's
-- "Push to Crowdin"). One row per unit, replaced by each push, so the editor can
-- tell whether the text it shows is what Crowdin got. A side table like
-- unit_crowdin: units and its hot queries stay as they are; rows go with the unit.

CREATE TABLE unit_pushes (
    unit_id        INTEGER NOT NULL PRIMARY KEY REFERENCES units (id) ON DELETE CASCADE,
    string_id      INTEGER NOT NULL,
    translation_id INTEGER NOT NULL,
    target         TEXT    NOT NULL, -- the plain text pushed
    approved       INTEGER NOT NULL, -- 1: approved on Crowdin by the push
    at             INTEGER NOT NULL  -- unix seconds
) WITHOUT ROWID;
