// Package backup snapshots the database and ships it to backup targets: a
// local directory and/or an SFTP server (the VPS — nothing but an SSH account
// is needed there).
//
// A snapshot is taken with VACUUM INTO on a separate connection, which in WAL
// mode neither blocks nor is blocked by the editor's writes, then compressed
// with zstd and uploaded under a temporary name and renamed, so a target
// never holds a partial file. The newest Keep snapshots are retained.
package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Thrapis/bellingua/internal/config"
	"github.com/Thrapis/bellingua/internal/store"
)

const (
	prefix = "bellingua-"
	suffix = ".db.zst"
	stamp  = "20060102-150405"
)

// Target is a place backups go to.
type Target interface {
	Name() string
	Put(ctx context.Context, name string, r io.Reader) error
	List(ctx context.Context) ([]string, error) // snapshot names, any order
	Get(ctx context.Context, name string, w io.Writer) error
	Remove(ctx context.Context, name string) error
	Close() error
}

// Targets opens every configured target. The caller closes them.
func Targets(cfg config.Backup) ([]Target, error) {
	var out []Target
	if cfg.Dir != "" {
		out = append(out, LocalDir(cfg.Dir))
	}
	if cfg.SFTP != nil {
		out = append(out, &SFTP{cfg: *cfg.SFTP})
	}
	if cfg.Data != nil {
		out = append(out, &DataServer{cfg: *cfg.Data})
	}
	return out, nil
}

// Snapshot writes a consistent zstd-compressed copy of the database at
// dbPath to w. The full-text index is about half the database and can be
// rebuilt from the units, so it is emptied in the copy (Restore rebuilds it).
func Snapshot(ctx context.Context, dbPath string, w io.Writer) error {
	dir, err := newBackupWorkDir(dbPath)
	if err != nil {
		return err
	}
	defer finishBackupWork(dir)
	return snapshot(ctx, dbPath, dir, w, nil, nil)
}

// Share of the snapshot stage taken by each step (the bar's weights); the
// rest is compression.
const (
	copyShare  = 0.40
	indexShare = 0.25
)

// only, when not empty, names the projects the snapshot keeps (see keepProjects).
func snapshot(ctx context.Context, dbPath, dir string, w io.Writer, only []string, report ProgressFunc) error {
	report.send(Progress{Stage: "snapshot", Message: "Copying the database"})
	tmpPath := filepath.Join(dir, snapshotDB) // VACUUM INTO creates the file
	defer os.Remove(tmpPath)                  // release the copy before upload; workspace cleanup retries on error

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)

	// The copy grows towards about the size of the source file.
	stopPoll := make(chan struct{})
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		var total int64
		if fi, err := os.Stat(dbPath); err == nil {
			total = fi.Size()
		}
		var m meter
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopPoll:
				return
			case <-tick.C:
				if fi, err := os.Stat(tmpPath); err == nil && total > 0 {
					n := fi.Size()
					report.send(Progress{
						Stage:    "snapshot",
						Message:  fmt.Sprintf("Copying the database · %s of ~%s", humanBytes(n), humanBytes(total)),
						Fraction: min(float64(n)/float64(total), 0.99) * copyShare,
						Speed:    m.rate(n),
					})
				}
			}
		}
	}()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", tmpPath)
	close(stopPoll)
	<-pollDone
	db.Close()
	if err != nil {
		return fmt.Errorf("vacuum into: %w", err)
	}

	if len(only) > 0 {
		report.send(Progress{Stage: "snapshot", Message: "Leaving out the projects not chosen", Fraction: copyShare})
		if err := keepProjects(ctx, tmpPath, only); err != nil {
			return err
		}
	}
	report.send(Progress{Stage: "snapshot", Message: "Dropping the search index (rebuilt on restore)", Fraction: copyShare})
	if err := stripIndex(ctx, tmpPath); err != nil {
		return fmt.Errorf("strip index: %w", err)
	}

	src, err := os.Open(tmpPath)
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	var m meter
	in := &countingReader{r: src, size: fi.Size(), onNew: func(n int64) {
		report.send(Progress{
			Stage:    "snapshot",
			Message:  fmt.Sprintf("Compressing · %s of %s", humanBytes(n), humanBytes(fi.Size())),
			Fraction: copyShare + indexShare + float64(n)/float64(max(fi.Size(), 1))*(1-copyShare-indexShare),
			Speed:    m.rate(n),
		})
	}}
	enc, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(0))
	if err != nil {
		return err
	}
	if _, err := io.Copy(enc, in); err != nil {
		enc.Close()
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	report.send(Progress{Stage: "snapshot", Message: "Snapshot ready", Fraction: 1})
	return nil
}

// metaPartial marks a snapshot that holds only some projects (JSON list of names).
const metaPartial = "backup_partial"

// keepProjects removes every project not named in only from the snapshot copy
// at path, and records the kept names in meta so a restore can tell the
// snapshot is partial. Unknown names are ignored; if none matches, it fails
// rather than produce an empty database. Nothing of a removed project (rows,
// history, glossary, reference languages) stays in the file.
func keepProjects(ctx context.Context, path string, only []string) error {
	st, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer st.Close()
	ps, err := st.Projects(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	var drop []int64
	var kept []string
	for _, p := range ps {
		if want[p.Name] {
			kept = append(kept, p.Name)
		} else {
			drop = append(drop, p.ID)
		}
	}
	if len(kept) == 0 {
		return fmt.Errorf("backup.projects %v matches no project", only)
	}
	if len(drop) == 0 {
		return nil // everything is chosen: a whole snapshot
	}
	if err := st.DeleteProjects(ctx, drop...); err != nil {
		return fmt.Errorf("leave out projects: %w", err)
	}
	b, _ := json.Marshal(kept)
	if err := st.SetMeta(ctx, metaPartial, string(b)); err != nil {
		return err
	}
	// Free the pages of the removed projects, so the file shrinks and holds no remnants.
	_, err = st.W.ExecContext(ctx, "VACUUM")
	return err
}

// PartialError is Restore's refusal to replace a database with a snapshot that
// holds only some projects.
type PartialError struct {
	Name     string
	Projects []string
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("snapshot %s holds only the projects %v; restoring it would replace the whole database and lose the others (a copy is kept as .bak). Restore with -allow-partial if that is what you want", e.Name, e.Projects)
}

// stripIndex empties the FTS index of the snapshot at path and compacts it.
func stripIndex(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"INSERT INTO units_fts(units_fts) VALUES ('delete-all')",
		// A plain FTS5 table keeps its segments after DELETE, so it is dropped.
		"DROP TABLE IF EXISTS unit_langs_fts",
		"INSERT OR REPLACE INTO meta (key, value) VALUES ('fts_stripped', '1')",
		"VACUUM",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// rebuildIndex restores the FTS index of a snapshot made by Snapshot.
func rebuildIndex(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var stripped string
	_ = db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'fts_stripped'").Scan(&stripped)
	if stripped != "1" {
		return nil
	}
	qs := []string{"INSERT INTO units_fts(units_fts) VALUES ('rebuild')"}
	// The reference index was dropped from the snapshot. A snapshot from before
	// migration 9 has no such table; opening the database builds it.
	var version int
	_ = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	if version >= 9 {
		qs = append(qs, store.RefIndexDDL,
			"DELETE FROM unit_langs_fts",
			"INSERT INTO unit_langs_fts (target, unit_id, lang) SELECT target, unit_id, lang FROM unit_langs")
	}
	for _, q := range append(qs, "DELETE FROM meta WHERE key = 'fts_stripped'") {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

var errPartial = errors.New("partial snapshot")

// takePartial checks the partial marker of a downloaded snapshot: without
// consent it fails with errPartial (and the kept names); with consent it
// removes the marker, since the restored database is then what it is.
func takePartial(ctx context.Context, path string, allow bool) ([]string, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var raw string
	if err := db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", metaPartial).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var kept []string
	_ = json.Unmarshal([]byte(raw), &kept)
	if !allow {
		return kept, errPartial
	}
	_, err = db.ExecContext(ctx, "DELETE FROM meta WHERE key = ?", metaPartial)
	return kept, err
}

// Result is the outcome of one backup run.
type Result struct {
	Name     string            `json:"name"`
	Size     int64             `json:"size"`
	At       time.Time         `json:"at"`
	Duration time.Duration     `json:"duration"`
	Errors   map[string]string `json:"errors,omitempty"` // target -> error
}

// Run takes one snapshot and uploads it to every target, pruning old ones.
func Run(ctx context.Context, dbPath string, targets []Target, keep int) (Result, error) {
	return RunScoped(ctx, dbPath, targets, keep, nil, nil)
}

// RunProgress is Run that reports its progress.
func RunProgress(ctx context.Context, dbPath string, targets []Target, keep int, report ProgressFunc) (Result, error) {
	return RunScoped(ctx, dbPath, targets, keep, nil, report)
}

// RunScoped is RunProgress for the named projects only (empty = all of them).
func RunScoped(ctx context.Context, dbPath string, targets []Target, keep int, only []string, report ProgressFunc) (Result, error) {
	start := time.Now()
	res := Result{Name: prefix + start.Format(stamp) + suffix, At: start}
	if len(targets) == 0 {
		return res, errors.New("backup: no target configured (set backup.dir, backup.sftp and/or backup.data)")
	}
	dir, err := newBackupWorkDir(dbPath)
	if err != nil {
		return res, err
	}
	defer finishBackupWork(dir)
	f, err := os.OpenFile(filepath.Join(dir, archiveFile), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return res, err
	}
	defer f.Close()
	if err := snapshot(ctx, dbPath, dir, f, only, report); err != nil {
		return res, err
	}
	if res.Size, err = f.Seek(0, io.SeekCurrent); err != nil {
		return res, err
	}

	var errs []error
	for i, t := range targets {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return res, err
		}
		where := "Uploading to " + targetLabel(t.Name())
		if len(targets) > 1 {
			where += fmt.Sprintf(" (%d/%d)", i+1, len(targets))
		}
		report.send(Progress{Stage: "upload", Message: where})
		var m meter
		body := &countingReader{r: f, size: res.Size, onNew: func(n int64) {
			report.send(Progress{
				Stage:    "upload",
				Message:  fmt.Sprintf("%s · %s of %s", where, humanBytes(n), humanBytes(res.Size)),
				Fraction: float64(n) / float64(max(res.Size, 1)),
				Speed:    m.rate(n),
			})
		}}
		err := t.Put(ctx, res.Name, body)
		if err == nil {
			report.send(Progress{Stage: "upload", Message: where + " · removing old snapshots", Fraction: 1})
			err = prune(ctx, t, keep)
		}
		if err != nil {
			if res.Errors == nil {
				res.Errors = map[string]string{}
			}
			res.Errors[t.Name()] = err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", t.Name(), err))
		}
	}
	res.Duration = time.Since(start)
	return res, errors.Join(errs...)
}

// snapshots returns t's snapshot names, oldest first.
func snapshots(ctx context.Context, t Target) ([]string, error) {
	all, err := t.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range all {
		if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) {
			out = append(out, n)
		}
	}
	sort.Strings(out) // the timestamp format sorts chronologically
	return out, nil
}

func prune(ctx context.Context, t Target, keep int) error {
	names, err := snapshots(ctx, t)
	if err != nil {
		return err
	}
	for len(names) > keep {
		if err := t.Remove(ctx, names[0]); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

// Latest returns the newest snapshot on t.
func Latest(ctx context.Context, t Target) (string, error) {
	names, err := snapshots(ctx, t)
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", fmt.Errorf("%s: no snapshots", t.Name())
	}
	return names[len(names)-1], nil
}

// List returns t's snapshots, newest first.
func List(ctx context.Context, t Target) ([]string, error) {
	names, err := snapshots(ctx, t)
	for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
		names[i], names[j] = names[j], names[i]
	}
	return names, err
}

// Restore replaces the database at dbPath with snapshot name from t. The
// database must not be open (stop the server first). The previous database
// is kept as dbPath+".bak".
func Restore(ctx context.Context, t Target, name, dbPath string) error {
	return RestoreScoped(ctx, t, name, dbPath, false)
}

// RestoreScoped is Restore that, with allowPartial, also accepts a snapshot of
// only some projects (and then drops its partial marker).
func RestoreScoped(ctx context.Context, t Target, name, dbPath string, allowPartial bool) error {
	if name == "" || name == "latest" {
		var err error
		if name, err = Latest(ctx, t); err != nil {
			return err
		}
	}
	tmpZst := dbPath + ".restore.zst"
	tmpDB := dbPath + ".restore"
	defer os.Remove(tmpZst)
	defer os.Remove(tmpDB)

	zf, err := os.Create(tmpZst)
	if err != nil {
		return err
	}
	err = t.Get(ctx, name, zf)
	if cerr := zf.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	if err := decompress(tmpZst, tmpDB); err != nil {
		return err
	}
	if err := integrity(ctx, tmpDB); err != nil {
		return err
	}
	if err := rebuildIndex(ctx, tmpDB); err != nil {
		return fmt.Errorf("rebuild search index: %w", err)
	}
	if kept, err := takePartial(ctx, tmpDB, allowPartial); err != nil {
		if errors.Is(err, errPartial) {
			return &PartialError{Name: name, Projects: kept}
		}
		return err
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + sfx); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("database seems to be in use (stop the server): %w", err)
		}
	}
	if _, err := os.Stat(dbPath); err == nil {
		if err := os.Rename(dbPath, dbPath+".bak"); err != nil {
			return fmt.Errorf("database seems to be in use (stop the server): %w", err)
		}
	}
	return os.Rename(tmpDB, dbPath)
}

func decompress(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dec, err := zstd.NewReader(in)
	if err != nil {
		return err
	}
	defer dec.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, dec); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func integrity(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("snapshot failed integrity check: %s", res)
	}
	return nil
}

// --- scheduler ---------------------------------------------------------------

// Status is reported to the UI.
type Status struct {
	Configured bool     `json:"configured"`
	Targets    []string `json:"targets"`
	Running    bool     `json:"running"`
	Dirty      bool     `json:"dirty"` // edits since the last successful backup
	Last       *Result  `json:"last,omitempty"`
	LastError  string   `json:"lastError,omitempty"`
	Interval   string   `json:"interval"`
}

// Manager runs backups on demand, on a timer when there were edits, and on
// shutdown. It is safe for concurrent use.
type Manager struct {
	st      *store.Store
	cfg     config.Backup
	targets []Target
	log     *slog.Logger

	mu      sync.Mutex
	reload  chan struct{} // told when Reconfigure changed the settings
	running bool
	lastRev int64
	last    *Result
	lastErr string
}

// NewManager builds a manager; with no targets it only reports status.
func NewManager(st *store.Store, cfg config.Backup, log *slog.Logger) (*Manager, error) {
	targets, err := Targets(cfg)
	if err != nil {
		return nil, err
	}
	cleanBackupWorkAtStartup(st.Path, log)
	return &Manager{st: st, cfg: cfg, targets: targets, log: log, lastRev: st.Rev(), reload: make(chan struct{}, 1)}, nil
}

// config returns the current settings and targets.
func (m *Manager) config() (config.Backup, []Target) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg, m.targets
}

// Reconfigure applies new backup settings (targets, interval, keep, projects)
// without a restart. It fails with ErrRunning while a backup is in progress,
// and leaves the old settings when the new ones are invalid.
func (m *Manager) Reconfigure(cfg config.Backup) error {
	targets, err := Targets(cfg)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		for _, t := range targets {
			t.Close()
		}
		return ErrRunning
	}
	old := m.targets
	m.cfg, m.targets = cfg, targets
	m.mu.Unlock()
	for _, t := range old {
		t.Close()
	}
	select {
	case m.reload <- struct{}{}:
	default:
	}
	return nil
}

// Status returns the current state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{
		Configured: len(m.targets) > 0, Running: m.running, Dirty: m.st.Rev() != m.lastRev,
		Last: m.last, LastError: m.lastErr, Interval: m.cfg.Interval.String(),
	}
	for _, t := range m.targets {
		s.Targets = append(s.Targets, t.Name())
	}
	return s
}

// Sizer is implemented by targets that can tell a snapshot's stored size.
type Sizer interface {
	Size(ctx context.Context, name string) (int64, error)
}

// loadLast learns the newest snapshot already on the targets (a backup made
// by an earlier run), so the status does not claim there is none. It never
// replaces a result of this run.
func (m *Manager) loadLast(ctx context.Context) {
	var best *Result
	var bestTarget Target
	_, targets := m.config()
	for _, t := range targets {
		names, err := snapshots(ctx, t)
		if err != nil {
			m.log.Warn("backup: listing snapshots", "target", t.Name(), "err", err)
			continue
		}
		if len(names) == 0 {
			continue
		}
		name := names[len(names)-1]
		at, err := time.ParseInLocation(stamp, strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix), time.Local)
		if err != nil {
			continue
		}
		if best == nil || at.After(best.At) {
			best, bestTarget = &Result{Name: name, At: at}, t
		}
	}
	if best == nil {
		return
	}
	if sz, ok := bestTarget.(Sizer); ok {
		if n, err := sz.Size(ctx, best.Name); err == nil {
			best.Size = n
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		m.last = best
	}
}

// ErrRunning is returned when a backup is already in progress.
var ErrRunning = errors.New("backup already running")

// Now runs a backup immediately.
func (m *Manager) Now(ctx context.Context) (Result, error) { return m.NowProgress(ctx, nil) }

// NowProgress is Now that reports its progress.
func (m *Manager) NowProgress(ctx context.Context, report ProgressFunc) (Result, error) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return Result{}, ErrRunning
	}
	m.running = true
	rev := m.st.Rev()
	cfg, targets := m.cfg, m.targets
	m.mu.Unlock()

	res, err := RunScoped(ctx, m.st.Path, targets, cfg.Keep, cfg.Projects, report)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = false
	if err != nil {
		m.lastErr = err.Error()
		m.log.Warn("backup failed", "err", err)
	} else {
		m.lastErr = ""
		m.lastRev = rev
		m.log.Info("backup done", "name", res.Name, "size", res.Size, "took", res.Duration.Round(time.Millisecond))
	}
	if err == nil || res.Size > 0 {
		m.last = &res
	}
	return res, err
}

// Loop backs up every Interval when there were edits, and once more when
// ctx ends (graceful shutdown). It returns after that final backup.
func (m *Manager) Loop(ctx context.Context) {
	go m.loadLast(ctx)
	for {
		cfg, targets := m.config()
		var timer *time.Ticker
		var tick <-chan time.Time
		if len(targets) > 0 && cfg.Interval > 0 {
			timer = time.NewTicker(cfg.Interval)
			tick = timer.C
		}
		stop := func() {
			if timer != nil {
				timer.Stop()
			}
		}
		select {
		case <-tick:
			stop()
			if m.Status().Dirty {
				m.Now(ctx)
			}
		case <-m.reload: // new settings: start over with them
			stop()
			go m.loadLast(ctx)
		case <-ctx.Done():
			stop()
			if len(targets) > 0 && m.Status().Dirty {
				m.log.Info("backup before exit")
				fin, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				m.Now(fin)
				cancel()
			}
			return
		}
	}
}

// Close releases target connections.
func (m *Manager) Close() {
	_, targets := m.config()
	for _, t := range targets {
		t.Close()
	}
}
