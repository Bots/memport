package hooks

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The spool keeps captures the server couldn't take (offline, server
// down) and sends them with a later capture, so a dropped connection
// doesn't drop turns. Each entry is a file holding already-scrubbed
// text, readable only by its owner, under a folder per server URL.

const (
	// spoolMax caps the queue; past it the oldest entries go.
	spoolMax = 1000
	// flushMax / flushBudget bound how much one capture sends from the
	// queue, so a long backlog can't hold up an agent's hook.
	flushMax    = 20
	flushBudget = 6 * time.Second
	// claimStale: a claim older than this belonged to a process that died
	// mid-send, and its entry is taken back.
	claimStale = 2 * time.Minute
)

type spoolEntry struct {
	Text   string `json:"text"`
	Source string `json:"source"`
	Queued int64  `json:"queued"`
}

// DefaultSpoolDir is where queued captures for server base live.
func DefaultSpoolDir(base string) string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	h := sha256.Sum256([]byte(base))
	return filepath.Join(dir, "memport", "spool", hex.EncodeToString(h[:6]))
}

// retryable says whether a failed capture should be queued: the server
// couldn't be reached or failed on its side. A refusal (bad token, too
// big, over quota) won't change by waiting.
func retryable(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Status >= 500 || api.Status == 429
	}
	var ue *url.Error
	var ne net.Error
	return errors.As(err, &ue) || errors.As(err, &ne)
}

func (r *Remote) enqueue(text, source string) error {
	if r.spool == "" {
		return errors.New("no spool folder")
	}
	if err := os.MkdirAll(r.spool, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(spoolEntry{Text: text, Source: source, Queued: time.Now().Unix()})
	var rnd [4]byte
	rand.Read(rnd[:])
	name := fmt.Sprintf("%019d-%s.json", time.Now().UnixNano(), hex.EncodeToString(rnd[:]))
	tmp := filepath.Join(r.spool, name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(r.spool, name)); err != nil {
		return err
	}
	r.trimSpool()
	return nil
}

// queued lists waiting entries, oldest first, leaving out those being
// sent now and taking back claims left by processes that died.
func (r *Remote) queued() []string {
	ents, err := os.ReadDir(r.spool)
	if err != nil {
		return nil
	}
	claimed := map[string]bool{}
	for _, e := range ents {
		n, ok := strings.CutSuffix(e.Name(), ".lock")
		if !ok {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > claimStale {
			os.Remove(filepath.Join(r.spool, e.Name()))
			continue
		}
		claimed[n] = true
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		// up to v0.1.6 a claim was the entry renamed to .sending
		if strings.HasSuffix(n, ".sending") {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > claimStale {
				os.Rename(filepath.Join(r.spool, n), filepath.Join(r.spool, strings.TrimSuffix(n, ".sending")))
				names = append(names, strings.TrimSuffix(n, ".sending"))
			}
			continue
		}
		if strings.HasSuffix(n, ".json") && !claimed[n] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func (r *Remote) trimSpool() {
	names := r.queued()
	for len(names) > spoolMax {
		os.Remove(filepath.Join(r.spool, names[0]))
		names = names[1:]
	}
}

// Queued reports how many captures wait to be sent.
func (r *Remote) Queued() int { return len(r.queued()) }

// Flush sends queued captures, oldest first, until the queue is empty,
// the server fails again, or the time budget runs out. Each entry is
// claimed by creating a lock file next to it, so two agents flushing at
// once never send the same one twice. (Renaming the entry isn't a safe
// claim: on Windows two processes can both succeed.)
func (r *Remote) Flush() (sent int) {
	if r.spool == "" {
		return 0
	}
	start := time.Now()
	for _, n := range r.queued() {
		if sent >= flushMax || time.Since(start) > flushBudget {
			return sent
		}
		path := filepath.Join(r.spool, n)
		lock := path + ".lock"
		l, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			continue // another process has it
		}
		l.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			os.Remove(lock) // sent by another process since we listed it
			continue
		}
		var e spoolEntry
		if json.Unmarshal(data, &e) != nil {
			os.Remove(path) // unreadable: nothing to retry
			os.Remove(lock)
			continue
		}
		var out struct{}
		err = r.post("/api/hook/capture", map[string]string{"text": e.Text, "source": e.Source}, &out)
		if err != nil && retryable(err) {
			os.Remove(lock) // still down: keep it, stop for now
			return sent
		}
		os.Remove(path) // sent, or refused for good; before the lock goes
		os.Remove(lock)
		if err == nil {
			sent++
		}
	}
	return sent
}
