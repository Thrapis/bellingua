package backup

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Thrapis/bellingua/internal/config"
)

func TestManagerCleansAbandonedBackupWork(t *testing.T) {
	st := newDB(t, "first")
	defer st.Close()

	child := exec.Command(os.Args[0], "-test.run=^$")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(filepath.Dir(st.Path), ".bellingua-backup-tmp")
	abandoned := filepath.Join(root, fmt.Sprintf("run-%d-1", child.Process.Pid))
	active := filepath.Join(root, fmt.Sprintf("run-%d-2", os.Getpid()))
	unrelated := filepath.Join(root, "unrelated")
	for _, dir := range []string{abandoned, active, unrelated} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"snapshot.db", "snapshot.db-journal", "archive.zst"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	foreignDir := filepath.Join(root, fmt.Sprintf("run-%d-3", child.Process.Pid))
	if err := os.Mkdir(foreignDir, 0o700); err != nil {
		t.Fatal(err)
	}
	foreignFile := filepath.Join(foreignDir, "keep.txt")
	if err := os.WriteFile(foreignFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager(st, config.Backup{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Errorf("abandoned work directory was not removed: %v", err)
	}
	for _, dir := range []string{active, unrelated} {
		if _, err := os.Stat(filepath.Join(dir, "snapshot.db")); err != nil {
			t.Errorf("work to preserve at %s: %v", dir, err)
		}
	}
	if _, err := os.Stat(foreignFile); err != nil {
		t.Errorf("unrecognized file in a scratch directory was not preserved: %v", err)
	}
}

func TestBackupCleansWorkDirOnReturn(t *testing.T) {
	st := newDB(t, "first")
	defer st.Close()
	target := LocalDir(t.TempDir())
	root := filepath.Join(filepath.Dir(st.Path), ".bellingua-backup-tmp")

	for _, tc := range []struct {
		name string
		only []string
	}{
		{name: "success"},
		{name: "failure", only: []string{"missing project"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sawArchive bool
			_, err := RunScoped(context.Background(), st.Path, []Target{target}, 1, tc.only, func(Progress) {
				files, err := filepath.Glob(filepath.Join(root, "run-*", "archive.zst"))
				if err != nil {
					t.Fatal(err)
				}
				sawArchive = sawArchive || len(files) == 1
			})
			if (err != nil) != (tc.only != nil) {
				t.Fatalf("backup error = %v", err)
			}
			if !sawArchive {
				t.Error("backup archive was not written in the scratch directory")
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Errorf("scratch directory after return: %v, %v", entries, err)
			}
		})
	}
}
