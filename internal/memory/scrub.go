package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/wiki"
)

// ScrubFinding is one stored item that contains secrets. Preview is
// the scrubbed text, so a report never repeats a secret.
type ScrubFinding struct {
	Tier    string   `json:"tier"` // vector | fact | wiki
	Ref     string   `json:"ref"`  // "#42", "self.db_url", "wiki/entities/x.md"
	Kinds   []string `json:"kinds"`
	Preview string   `json:"preview"`
}

type ScrubReport struct {
	DryRun   bool           `json:"dry_run"`
	Findings []ScrubFinding `json:"findings"`
	// Skipped lists findings left alone, with why (e.g. the wiki is
	// an external vault and --wiki wasn't given).
	Skipped []string `json:"skipped,omitempty"`
	// Backup is where the originals were saved before changing
	// anything. It still contains the secrets: delete it once the
	// result looks right.
	Backup string `json:"backup,omitempty"`
}

// ScrubOptions: IncludeExternalWiki allows rewriting files in a wiki
// that lives outside the memport root (e.g. an Obsidian vault set via
// MEMPORT_WIKI_PATH). Off by default: those are the user's own notes.
type ScrubOptions struct {
	DryRun              bool
	IncludeExternalWiki bool
}

// ExternalWiki reports whether the wiki lives outside the memory root.
func (m *PortableMemory) ExternalWiki() bool {
	return filepath.Clean(m.Wiki.Path) != filepath.Join(m.Root, "wiki")
}

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, "[REDACTED:"); i > 60 {
		s = "..." + s[i-60:]
	}
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}

// Scrub runs the secret scrubber over everything already stored,
// which predates scrub-on-write. With DryRun it only reports.
// Otherwise it first copies the originals to <root>/backups/, then
// rewrites: chunks are re-embedded, facts keep their source, and a
// changed wiki page gets its index.md line rebuilt (the index keeps a
// 100-char excerpt that can hold half a token the patterns miss).
func (m *PortableMemory) Scrub(opts ScrubOptions) (ScrubReport, error) {
	rep := ScrubReport{DryRun: opts.DryRun, Findings: []ScrubFinding{}}

	type chunkFix struct {
		id   int64
		text string
	}
	var chunkFixes []chunkFix
	chunks, err := m.Vector.All()
	if err != nil {
		return rep, fmt.Errorf("memory: scrub: read chunks: %w", err)
	}
	for _, c := range chunks {
		r := redact.Text(c.Text)
		if !r.Changed() {
			continue
		}
		chunkFixes = append(chunkFixes, chunkFix{c.ID, r.Text})
		rep.Findings = append(rep.Findings, ScrubFinding{Tier: "vector", Ref: fmt.Sprintf("#%d", c.ID), Kinds: r.Kinds, Preview: preview(r.Text)})
	}

	type factFix struct{ entity, key, value string }
	var factFixes []factFix
	facts, err := m.Structured.AllFacts()
	if err != nil {
		return rep, fmt.Errorf("memory: scrub: read facts: %w", err)
	}
	for _, f := range facts {
		r := redact.Text(f.Value)
		if !r.Changed() {
			continue
		}
		factFixes = append(factFixes, factFix{f.Entity, f.Key, r.Text})
		rep.Findings = append(rep.Findings, ScrubFinding{Tier: "fact", Ref: f.Entity + "." + f.Key, Kinds: r.Kinds, Preview: preview(r.Text)})
	}

	type fileFix struct{ path, text string }
	var fileFixes []fileFix
	files, err := m.Wiki.Files()
	if err != nil {
		return rep, fmt.Errorf("memory: scrub: list wiki: %w", err)
	}
	external := m.ExternalWiki()
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return rep, fmt.Errorf("memory: scrub: read %s: %w", path, err)
		}
		r := redact.Text(string(raw))
		if !r.Changed() {
			continue
		}
		rel, _ := filepath.Rel(m.Wiki.Path, path)
		ref := "wiki/" + filepath.ToSlash(rel)
		if external && !opts.IncludeExternalWiki {
			rep.Skipped = append(rep.Skipped, ref+": in an external wiki ("+m.Wiki.Path+"); pass --wiki to rewrite it")
		}
		fileFixes = append(fileFixes, fileFix{path, r.Text})
		rep.Findings = append(rep.Findings, ScrubFinding{Tier: "wiki", Ref: ref, Kinds: r.Kinds, Preview: preview(r.Text)})
		if base := filepath.Base(path); base != "index.md" && base != "log.md" && redact.Text(base).Changed() {
			rep.Skipped = append(rep.Skipped, ref+": the file name itself looks like a secret; rename or delete it by hand")
		}
	}
	if external && !opts.IncludeExternalWiki {
		fileFixes = nil
	}

	if opts.DryRun || (len(chunkFixes) == 0 && len(factFixes) == 0 && len(fileFixes) == 0) {
		return rep, nil
	}

	backup := filepath.Join(m.Root, "backups", "pre-scrub-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(backup, 0o700); err != nil {
		return rep, fmt.Errorf("memory: scrub: backup dir: %w", err)
	}
	if err := m.Vector.BackupTo(filepath.Join(backup, "vectors.db")); err != nil {
		return rep, fmt.Errorf("memory: scrub: back up vectors.db: %w", err)
	}
	if err := m.Structured.BackupTo(filepath.Join(backup, "facts.db")); err != nil {
		return rep, fmt.Errorf("memory: scrub: back up facts.db: %w", err)
	}
	for _, f := range fileFixes {
		rel, _ := filepath.Rel(m.Wiki.Path, f.path)
		dst := filepath.Join(backup, "wiki", rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return rep, err
		}
		orig, err := os.ReadFile(f.path)
		if err != nil {
			return rep, err
		}
		if err := os.WriteFile(dst, orig, 0o600); err != nil {
			return rep, err
		}
	}
	rep.Backup = backup

	for _, c := range chunkFixes {
		if err := m.Vector.Rewrite(c.id, c.text); err != nil {
			return rep, fmt.Errorf("memory: scrub: rewrite #%d: %w", c.id, err)
		}
	}
	for _, f := range factFixes {
		if err := m.Structured.SetValue(f.entity, f.key, f.value); err != nil {
			return rep, fmt.Errorf("memory: scrub: fact %s.%s: %w", f.entity, f.key, err)
		}
	}
	for _, f := range fileFixes {
		mode := os.FileMode(0o644)
		if st, err := os.Stat(f.path); err == nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(f.path, []byte(f.text), mode); err != nil {
			return rep, fmt.Errorf("memory: scrub: write %s: %w", f.path, err)
		}
	}
	for _, f := range fileFixes {
		base := filepath.Base(f.path)
		if base == "index.md" || base == "log.md" {
			continue
		}
		cat := filepath.Base(filepath.Dir(f.path))
		if err := m.Wiki.RefreshIndexEntry(cat, strings.TrimSuffix(base, ".md")); err != nil && err != wiki.ErrBadPath {
			return rep, fmt.Errorf("memory: scrub: index entry for %s: %w", base, err)
		}
	}
	return rep, nil
}
