//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || illumos || windows)

package flow

import "os"

// openLedger fails closed where the standard library offers no exclusive file
// lock (solaris, aix, plan9, js, wasip1): without one, two processes could
// both execute an approved effect, so no gate opens and no Effect runs.
func openLedger(string) (*os.File, error) { return nil, ErrLedgerUnsupported }
