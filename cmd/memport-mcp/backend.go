package main

import (
	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
)

// backend is where the tools read and write: a local memory root, or a
// memport-web server reached with an API token (--remote).
type backend interface {
	Remember(text, source string) (memory.RememberResult, error)
	Recall(query string, topK int) (memory.RecallResult, error)
	Forget(id int64) (bool, error)
	Stats() (memory.Stats, error)
	// CapturePaused reports whether the user has paused capture, which
	// an agent's own saves respect too.
	CapturePaused() bool
	Close() error
}

// localBackend is a memory root on this machine.
type localBackend struct{ *memory.PortableMemory }

// remoteBackend is a memport-web server.
type remoteBackend struct{ *hooks.Remote }

// CapturePaused asks the server; if it can't be reached, saving is
// allowed and fails on its own with a clearer error.
func (r remoteBackend) CapturePaused() bool {
	s, err := r.Stats()
	return err == nil && s.CapturePaused
}

func (remoteBackend) Close() error { return nil }
