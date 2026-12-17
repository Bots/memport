package main

import (
	"errors"
	"fmt"
	iofs "io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/Bots/memport/integrations"
	"github.com/Bots/memport/internal/doctor"
	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/version"
)

// cmdDoctor checks how this machine's agents reach memport. Exit status
// 1 when anything failed, so it can run in scripts.
func cmdDoctor(args []string) {
	home, err := os.UserHomeDir()
	if err != nil {
		fail(err)
	}
	plugin, _ := iofs.Sub(integrations.Hermes, "hermes/memport")
	findings := doctor.Run(doctor.Env{
		Home:        home,
		HermesHome:  hermesHome(home),
		Self:        version.String(),
		EnvRemote:   strings.TrimRight(os.Getenv("MEMPORT_REMOTE"), "/"),
		Version:     doctor.RunVersion,
		CheckRemote: checkRemote,
		CheckLocal:  checkLocal,
		HermesFiles: plugin,
	})
	failed := false
	for _, f := range findings {
		fmt.Printf("%-4s  %s: %s\n", f.Level, f.Area, f.Msg)
		failed = failed || f.Level == doctor.Fail
	}
	if failed {
		os.Exit(1)
	}
}

func checkRemote(url, tokenFile string) doctor.RemoteStatus {
	var st doctor.RemoteStatus
	if fi, err := os.Stat(tokenFile); err == nil {
		st.TokenMode = fi.Mode().Perm()
	}
	r, err := hooks.LoadRemote(url, tokenFile)
	if err != nil {
		st.Err = err
		return st
	}
	st.Queued = r.Queued()
	s, err := r.Stats()
	var api *hooks.APIError
	switch {
	case err == nil:
		st.Scope, st.Embedder, st.Stale, st.Paused, st.Memories = "full", s.Embedder, s.StaleModelChunks, s.CapturePaused, s.VectorChunks
	case errors.As(err, &api) && api.Status == http.StatusForbidden:
		// a capture token: it can't read stats, only capture and recall
		st.Scope = "capture"
		if err := r.Check(); err != nil {
			st.Err = fmt.Errorf("capture token refused: %w", err)
		}
		st.Embedder = "(a capture token can't see it)"
	case errors.As(err, &api) && api.Status == http.StatusUnauthorized:
		st.Err = fmt.Errorf("token in %s was refused (revoked?); make a new one on the Account page", tokenFile)
	default:
		st.Err = err
	}
	return st
}

func checkLocal(root string) doctor.LocalStatus {
	if root == "" {
		root = defaultRoot()
	}
	mem, err := openMem(root)
	if err != nil {
		return doctor.LocalStatus{Err: err}
	}
	defer mem.Close()
	s, err := mem.Stats()
	if err != nil {
		return doctor.LocalStatus{Err: err}
	}
	return doctor.LocalStatus{Embedder: s.Embedder, Note: s.EmbedderNote, Memories: s.VectorChunks, Stale: s.StaleModelChunks}
}
