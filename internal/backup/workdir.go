package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

const (
	workDirName = ".bellingua-backup-tmp"
	snapshotDB  = "snapshot.db"
	archiveFile = "archive.zst"
)

var workRunName = regexp.MustCompile(`^run-([1-9][0-9]*)-[0-9]+$`)

func backupWorkRoot(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), workDirName)
}

func newBackupWorkDir(dbPath string) (string, error) {
	dir := backupWorkRoot(dbPath)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	root, err := openBackupWorkRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := cleanAbandonedWork(root); err != nil {
		slog.Warn("backup: cleaning abandoned scratch files", "err", err)
	}
	return os.MkdirTemp(dir, fmt.Sprintf("run-%d-", os.Getpid()))
}

func openBackupWorkRoot(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("backup scratch path is not a directory: %s", dir)
	}
	return os.OpenRoot(dir)
}

func cleanBackupWorkAtStartup(dbPath string, log *slog.Logger) {
	root, err := openBackupWorkRoot(backupWorkRoot(dbPath))
	if err == nil {
		defer root.Close()
		err = cleanAbandonedWork(root)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("backup: cleaning abandoned scratch files", "err", err)
	}
}

func cleanAbandonedWork(root *os.Root) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		match := workRunName.FindStringSubmatch(entry.Name())
		if !entry.IsDir() || match == nil {
			continue
		}
		// CLI and server backups may overlap. Only reclaim a run when
		// its owning process is known to have exited.
		pid, err := strconv.ParseInt(match[1], 10, 32)
		if err == nil && backupProcessExited(int(pid)) {
			errs = append(errs, removeBackupWork(root, entry.Name()))
		}
	}
	return errors.Join(errs...)
}

func removeBackupWork(root *os.Root, name string) error {
	var errs []error
	// Never recursively delete a scratch directory: leave unfamiliar files
	// alone, even inside a directory that matches our run naming convention.
	for _, file := range []string{archiveFile, snapshotDB, snapshotDB + "-journal", snapshotDB + "-wal", snapshotDB + "-shm"} {
		path := filepath.Join(name, file)
		info, err := root.Lstat(path)
		if err == nil && info.Mode().IsRegular() {
			err = root.Remove(path)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func finishBackupWork(dir string) {
	root, err := openBackupWorkRoot(filepath.Dir(dir))
	if err == nil {
		defer root.Close()
		err = removeBackupWork(root, filepath.Base(dir))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("backup: cleaning scratch files", "err", err)
	}
}
