// Package tenants keeps one memport memory per tenant for hosted
// memport-web: each tenant is a plain memport root at
// <dir>/<tenant-id>/, opened on demand and closed when idle.
package tenants

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Bots/memport/internal/accounts"
	"github.com/Bots/memport/internal/memory"
)

// Opener opens a memport root. Tests swap in a fixed embedder.
type Opener func(root string) (*memory.PortableMemory, error)

// DefaultOpener opens a root with no external wiki path: in hosted
// mode MEMPORT_WIKI_PATH must never apply.
func DefaultOpener(root string) (*memory.PortableMemory, error) {
	return memory.Open(root, memory.Options{})
}

type entry struct {
	mem  *memory.PortableMemory
	refs int
	last time.Time
}

type Pool struct {
	dir     string
	maxOpen int
	open    Opener
	now     func() time.Time

	mu      sync.Mutex
	entries map[string]*entry
	usage   map[string]usageCache
}

type usageCache struct {
	bytes int64
	at    time.Time
}

func NewPool(dir string, maxOpen int, open Opener) (*Pool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if maxOpen <= 0 {
		maxOpen = 32
	}
	if open == nil {
		open = DefaultOpener
	}
	return &Pool{dir: dir, maxOpen: maxOpen, open: open, now: time.Now,
		entries: map[string]*entry{}, usage: map[string]usageCache{}}, nil
}

var ErrBadTenant = errors.New("tenants: invalid tenant id")

// Root is the directory of one tenant's memory.
func (p *Pool) Root(tenantID string) (string, error) {
	if !accounts.ValidTenantID(tenantID) {
		return "", ErrBadTenant
	}
	return filepath.Join(p.dir, tenantID), nil
}

// Acquire returns the tenant's memory, opening it if needed. Call
// release when the request is done; until then it won't be closed.
func (p *Pool) Acquire(tenantID string) (*memory.PortableMemory, func(), error) {
	root, err := p.Root(tenantID)
	if err != nil {
		return nil, nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.entries[tenantID]
	if !ok {
		p.evictLocked()
		mem, err := p.open(root)
		if err != nil {
			return nil, nil, err
		}
		e = &entry{mem: mem}
		p.entries[tenantID] = e
	}
	e.refs++
	e.last = p.now()
	var once sync.Once
	return e.mem, func() {
		once.Do(func() {
			p.mu.Lock()
			e.refs--
			p.mu.Unlock()
		})
	}, nil
}

// evictLocked closes idle memories, least recently used first, until
// there's room for one more.
func (p *Pool) evictLocked() {
	if len(p.entries) < p.maxOpen {
		return
	}
	type idle struct {
		id   string
		last time.Time
	}
	var cands []idle
	for id, e := range p.entries {
		if e.refs == 0 {
			cands = append(cands, idle{id, e.last})
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].last.Before(cands[j].last) })
	for _, c := range cands {
		if len(p.entries) < p.maxOpen {
			return
		}
		_ = p.entries[c.id].mem.Close()
		delete(p.entries, c.id)
	}
}

// Remove closes a tenant's memory and deletes its directory (account
// deletion). It waits for in-flight requests on it to finish.
func (p *Pool) Remove(tenantID string) error {
	root, err := p.Root(tenantID)
	if err != nil {
		return err
	}
	for {
		p.mu.Lock()
		e, ok := p.entries[tenantID]
		if !ok || e.refs == 0 {
			if ok {
				_ = e.mem.Close()
				delete(p.entries, tenantID)
			}
			delete(p.usage, tenantID)
			err := os.RemoveAll(root)
			p.mu.Unlock()
			return err
		}
		p.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
}

// usageTTL is how long a measured size is trusted.
const usageTTL = time.Minute

// Usage is the tenant directory's size in bytes, cached briefly.
func (p *Pool) Usage(tenantID string) (int64, error) {
	root, err := p.Root(tenantID)
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	c, ok := p.usage[tenantID]
	p.mu.Unlock()
	if ok && p.now().Sub(c.at) < usageTTL {
		return c.bytes, nil
	}
	var total int64
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	p.usage[tenantID] = usageCache{total, p.now()}
	p.mu.Unlock()
	return total, nil
}

// Touched forgets the cached size after a write.
func (p *Pool) Touched(tenantID string) {
	p.mu.Lock()
	delete(p.usage, tenantID)
	p.mu.Unlock()
}

// Close closes every open memory.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, e := range p.entries {
		_ = e.mem.Close()
		delete(p.entries, id)
	}
}
