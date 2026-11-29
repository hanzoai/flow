//go:build windows

package flow

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// errSharingViolation is ERROR_SHARING_VIOLATION (winerror.h), which package
// syscall does not name.
const errSharingViolation syscall.Errno = 32

// openLedger opens the approval ledger with no sharing, so no other handle —
// in this or any process — can open it while the Gate holds it. Windows
// releases the handle when the process exits, so a crash never leaves it held.
func openLedger(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("flow: open approval ledger: %w", err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errSharingViolation) {
			return nil, fmt.Errorf("%w: %s", ErrLedgerLocked, path)
		}
		return nil, fmt.Errorf("flow: open approval ledger: %w", err)
	}
	return os.NewFile(uintptr(h), path), nil
}
