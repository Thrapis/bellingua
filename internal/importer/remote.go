package importer

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/Thrapis/bellingua/internal/model"
	"github.com/Thrapis/bellingua/internal/qa"
	"github.com/Thrapis/bellingua/internal/store"
)

// RemoteUnit is one string fetched from a remote project (Crowdin). Texts are
// plain strings; there is no code detection beyond what the QA mask does.
type RemoteUnit struct {
	Key, Context string
	RemoteID     int64 // the remote string id (Crowdin), 0 = unknown
	Source       string
	Target       string
	HasTarget    bool
	State        model.State // of the target; ignored without one
	At           int64       // when the remote made the target (unix seconds), 0 = unknown
}

// RemoteFile is one source file of a remote project.
type RemoteFile struct {
	Path  string // slash-separated, no leading slash
	Units []RemoteUnit
}

// RemoteOptions tunes ImportFilesOpt.
type RemoteOptions struct {
	// TakeNewer lets a remote translation that differs from a human one, and was
	// made after the unit's last edit here, replace it (approved units too). The
	// replaced text stays in the unit's history. Off, human work is never overwritten.
	TakeNewer bool
}

// ImportFiles writes already fetched files into a project with exactly the
// merge rules of a tree import (see the package comment): human work is never
// overwritten, a changed source flags the unit, missing keys become obsolete.
// Files are stored as Crowdin CSV, so export mirrors them as such.
func ImportFiles(ctx context.Context, st *store.Store, runner *qa.Runner, projectID int64, files []RemoteFile,
	progress func(done, total int), log *slog.Logger) (Stats, error) {
	return ImportFilesOpt(ctx, st, runner, projectID, files, RemoteOptions{}, progress, log)
}

// ImportFilesOpt is ImportFiles with options.
func ImportFilesOpt(ctx context.Context, st *store.Store, runner *qa.Runner, projectID int64, files []RemoteFile,
	opt RemoteOptions, progress func(done, total int), log *slog.Logger) (Stats, error) {
	start := time.Now()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sorted := append([]RemoteFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	paths := make([]string, len(sorted))
	results := make(chan parsed, len(sorted))
	for i, f := range sorted {
		paths[i] = f.Path
		p := parsed{path: f.Path, format: CrowdinCSV, units: make([]unit, len(f.Units))}
		for j, u := range f.Units {
			x := unit{key: u.Key, context: u.Context, src: []model.Piece{{Text: u.Source}}, at: u.At}
			if u.HasTarget && u.Target != "" {
				x.tgt, x.state = []model.Piece{{Text: u.Target}}, u.State
			}
			x.mask = runner.Mask(qa.Unit{Source: x.src, Target: x.tgt, State: x.state})
			p.units[j] = x
		}
		results <- p
	}
	close(results)
	stats, err := writeAll(ctx, st, runner, projectID, CrowdinCSV, paths, results, progress, log, opt.TakeNewer)
	stats.Duration = time.Since(start)
	return stats, err
}

// ImportRemoteLang attaches the texts of a reference language fetched from a
// remote project to the existing units, matched by (file path, key) like
// ImportLang: it never creates units, replaces everything the language had,
// and marks a text outdated when its source differs from the project's.
func ImportRemoteLang(ctx context.Context, st *store.Store, projectID int64, lang string, files []RemoteFile) (LangStats, error) {
	start := time.Now()
	stats := LangStats{Lang: lang}
	p, err := st.Project(ctx, projectID)
	if err != nil {
		return stats, err
	}
	if sameLang(lang, p.SourceLang) || sameLang(lang, p.TargetLang) {
		return stats, fmt.Errorf("%q: %w", lang, store.ErrMainLang)
	}
	err = st.Write(ctx, func(tx *sql.Tx) error {
		w, err := store.NewLangWriter(ctx, tx, p, lang)
		if err != nil {
			return err
		}
		defer w.Close()
		for _, f := range files {
			units, err := w.Units(f.Path)
			if err != nil {
				return err
			}
			if units == nil {
				stats.UnknownFiles++
				continue
			}
			stats.Files++
			for _, u := range f.Units {
				if !u.HasTarget || u.Target == "" {
					stats.NoTarget++
					continue
				}
				ref, ok := units[u.Key]
				if !ok {
					stats.UnknownUnits++
					continue
				}
				h := store.SourceHash(u.Source)
				if h != ref.SourceHash {
					stats.Outdated++
				}
				if err := w.Put(ref.ID, []model.Piece{{Text: u.Target}}, u.State, h); err != nil {
					return err
				}
				stats.Stored++
			}
		}
		return w.Finish(time.Now().Unix())
	})
	stats.Duration = time.Since(start)
	return stats, err
}

// CrowdinIDs lists the remote string ids of fetched files, for
// store.SetCrowdinIDs once ImportFiles has written the units.
func CrowdinIDs(files []RemoteFile) []store.CrowdinID {
	var out []store.CrowdinID
	for _, f := range files {
		for _, u := range f.Units {
			if u.RemoteID != 0 {
				out = append(out, store.CrowdinID{Path: f.Path, Key: u.Key, StringID: u.RemoteID})
			}
		}
	}
	return out
}
