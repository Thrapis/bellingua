//go:build unix

package backup

import "golang.org/x/sys/unix"

func backupProcessExited(pid int) bool {
	return unix.Kill(pid, 0) == unix.ESRCH
}
