package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// LinkCrowdin is the kind of a link to a Crowdin project.
const LinkCrowdin = "crowdin"

// Link ties a project to the remote project it is pulled from (migration 10).
// The access token is not part of it.
type Link struct {
	ProjectID  int64  `json:"projectId"`
	Kind       string `json:"kind"`
	RemoteID   int64  `json:"remoteId"`
	Identifier string `json:"identifier"` // lower case, as in Crowdin editor URLs
	BaseURL    string `json:"baseUrl,omitempty"`
	SourceLang string `json:"sourceLang"` // the remote's own language ids
	TargetLang string `json:"targetLang"`
	LastPull   int64  `json:"lastPull"` // unix seconds, 0 = never
}

const linkCols = "project_id, kind, remote_id, identifier, base_url, source_lang, target_lang, last_pull"

func scanLink(sc interface{ Scan(...any) error }) (Link, error) {
	var l Link
	err := sc.Scan(&l.ProjectID, &l.Kind, &l.RemoteID, &l.Identifier, &l.BaseURL, &l.SourceLang, &l.TargetLang, &l.LastPull)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// Link returns a project's link of one kind, or ErrNotFound.
func (s *Store) Link(ctx context.Context, projectID int64, kind string) (Link, error) {
	return scanLink(s.R.QueryRowContext(ctx, "SELECT "+linkCols+" FROM project_links WHERE project_id = ? AND kind = ?", projectID, kind))
}

// LinkByIdentifier finds the project linked under an editor identifier.
func (s *Store) LinkByIdentifier(ctx context.Context, kind, identifier string) (Link, error) {
	return scanLink(s.R.QueryRowContext(ctx, "SELECT "+linkCols+" FROM project_links WHERE kind = ? AND identifier = ? AND identifier <> '' LIMIT 1",
		kind, strings.ToLower(identifier)))
}

// SetLink creates or replaces a link; when it was last pulled is kept.
func (s *Store) SetLink(ctx context.Context, l Link) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO project_links (project_id, kind, remote_id, identifier, base_url, source_lang, target_lang)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id, kind) DO UPDATE SET remote_id = excluded.remote_id, identifier = excluded.identifier,
				base_url = excluded.base_url, source_lang = excluded.source_lang, target_lang = excluded.target_lang`,
			l.ProjectID, l.Kind, l.RemoteID, strings.ToLower(l.Identifier), l.BaseURL, l.SourceLang, l.TargetLang)
		return err
	})
}

// MarkPulled records the time of a finished pull.
func (s *Store) MarkPulled(ctx context.Context, projectID int64, kind string, at int64) error {
	if at == 0 {
		at = time.Now().Unix()
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE project_links SET last_pull = ? WHERE project_id = ? AND kind = ?", at, projectID, kind)
		return err
	})
}

// CrowdinID names a unit by (file path, key) and gives its Crowdin string id.
type CrowdinID struct {
	Path     string
	Key      string
	StringID int64
}

// SetCrowdinIDs replaces the Crowdin string ids of a project's units (migration
// 12): ids from an earlier pull that are not in ids any more are dropped.
// Entries naming a file or key the project does not have are ignored.
func (s *Store) SetCrowdinIDs(ctx context.Context, projectID int64, ids []CrowdinID) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM unit_crowdin WHERE unit_id IN
			(SELECT id FROM units WHERE project_id = ?)`, projectID); err != nil {
			return err
		}
		find, err := tx.PrepareContext(ctx, `SELECT u.id FROM units u JOIN files f ON f.id = u.file_id
			WHERE f.project_id = ? AND f.path = ? AND u.key = ? ORDER BY u.obsolete LIMIT 1`)
		if err != nil {
			return err
		}
		defer find.Close()
		ins, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO unit_crowdin (unit_id, string_id) VALUES (?, ?)")
		if err != nil {
			return err
		}
		defer ins.Close()
		for _, c := range ids {
			var id int64
			switch err := find.QueryRowContext(ctx, projectID, c.Path, c.Key).Scan(&id); err {
			case nil:
			case sql.ErrNoRows:
				continue
			default:
				return err
			}
			if _, err := ins.ExecContext(ctx, id, c.StringID); err != nil {
				return err
			}
		}
		return nil
	})
}

// UnitByCrowdinID finds the unit of a project that was pulled as Crowdin string
// stringID; ok is false when there is none (or it is hidden as obsolete).
func (s *Store) UnitByCrowdinID(ctx context.Context, projectID, stringID int64) (id int64, ok bool, err error) {
	err = s.R.QueryRowContext(ctx, `SELECT u.id FROM unit_crowdin c JOIN units u ON u.id = c.unit_id
		WHERE c.string_id = ? AND u.project_id = ? AND u.obsolete = 0 LIMIT 1`, stringID, projectID).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return id, err == nil, err
}

// CrowdinIDs maps unit id to Crowdin string id for a project.
func (s *Store) CrowdinIDs(ctx context.Context, projectID int64) (map[int64]int64, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT c.unit_id, c.string_id FROM unit_crowdin c
		JOIN units u ON u.id = c.unit_id WHERE u.project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var u, sid int64
		if err := rows.Scan(&u, &sid); err != nil {
			return nil, err
		}
		out[u] = sid
	}
	return out, rows.Err()
}

// CrowdinStringID is the Crowdin string id a unit was pulled as.
func (s *Store) CrowdinStringID(ctx context.Context, unitID int64) (id int64, ok bool, err error) {
	err = s.R.QueryRowContext(ctx, "SELECT string_id FROM unit_crowdin WHERE unit_id = ?", unitID).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return id, err == nil, err
}

// CrowdinPush is the last push of a unit's translation to Crowdin (migration 13).
type CrowdinPush struct {
	UnitID        int64  `json:"-"`
	StringID      int64  `json:"stringId"`
	TranslationID int64  `json:"translationId"`
	Target        string `json:"target"`   // the plain text pushed
	Approved      bool   `json:"approved"` // approved on Crowdin by the push
	At            int64  `json:"at"`
}

// SetCrowdinPush records a push, replacing the unit's earlier one.
func (s *Store) SetCrowdinPush(ctx context.Context, p CrowdinPush) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO unit_pushes
			(unit_id, string_id, translation_id, target, approved, at) VALUES (?, ?, ?, ?, ?, ?)`,
			p.UnitID, p.StringID, p.TranslationID, p.Target, p.Approved, p.At)
		return err
	})
}

// CrowdinPushOf is a unit's last push; ok is false when it was never pushed.
func (s *Store) CrowdinPushOf(ctx context.Context, unitID int64) (p CrowdinPush, ok bool, err error) {
	err = s.R.QueryRowContext(ctx, `SELECT unit_id, string_id, translation_id, target, approved, at
		FROM unit_pushes WHERE unit_id = ?`, unitID).Scan(&p.UnitID, &p.StringID, &p.TranslationID, &p.Target, &p.Approved, &p.At)
	if err == sql.ErrNoRows {
		return p, false, nil
	}
	return p, err == nil, err
}
