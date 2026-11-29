//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly || illumos

package flow

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openLedger opens the approval ledger and takes an exclusive, non-blocking
// advisory lock on it for the life of the file. The kernel drops the lock when
// the process exits, so a crash never leaves the ledger locked.
func openLedger(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("flow: open approval ledger: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrLedgerLocked, path)
		}
		return nil, fmt.Errorf("flow: lock approval ledger: %w", err)
	}
	return f, nil
}
