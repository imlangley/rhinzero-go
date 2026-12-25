//go:build !linux

package panel

import "syscall"

// Production is Linux; elsewhere the numbers are simply unknown.
func diskSpace(string) (free, total uint64) { return 0, 0 }

func memoryUse() (used, high uint64) { return 0, 0 }

func freeBind(_, _ string, _ syscall.RawConn) error { return nil }
