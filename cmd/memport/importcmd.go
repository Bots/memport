package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Bots/memport/internal/chatimport"
	"github.com/Bots/memport/internal/hooks"
)

// cmdImport brings in what other assistants kept: ChatGPT, Claude.ai
// and Gemini (Google Takeout) exports, old Claude Code transcripts,
// lists of saved memories, and memport exports. Running it again only
// adds what's new.
func cmdImport(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	remote := fs.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL instead of a local root (env MEMPORT_REMOTE)")
	tokenFile := fs.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "full-access API token file for --remote; a capture token can't import (env MEMPORT_TOKEN_FILE)")
	sinceArg := fs.String("since", "", "only what was said on or after this date (YYYY-MM-DD)")
	source := fs.String("source", "notes", "for a .txt/.md list of memories: where it came from, e.g. chatgpt (stored as import:<source>)")
	dryRun := fs.Bool("dry-run", false, "say what would be stored, store nothing")
	verbose := fs.Bool("v", false, "with --dry-run, show the saved memories found and a few turns")
	parseFlags(fs, args)
	if fs.NArg() == 0 {
		fail(fmt.Errorf(`usage: memport import [--dry-run] [--since YYYY-MM-DD] [--remote URL --token-file FILE] <export.zip|file|folder>...

  ChatGPT     Settings > Data controls > Export data: the zip (or its conversations.json).
              Brings in your chats, ChatGPT's saved memories and your custom instructions.
  Claude.ai   Settings > Privacy > Export data: the zip. Chats plus Claude's memory.
  Gemini      takeout.google.com, My Activity > Gemini Apps, JSON: MyActivity.json.
  Claude Code ~/.claude/projects: transcripts from before memport was hooked in.
  Any list    a .txt or .md file, one memory per line, e.g. ChatGPT's
              Settings > Personalization > Manage memories copied out (--source chatgpt).`))
	}
	var since time.Time
	if *sinceArg != "" {
		t, err := time.ParseInLocation("2006-01-02", *sinceArg, time.Local)
		if err != nil {
			fail(fmt.Errorf("--since: want YYYY-MM-DD: %w", err))
		}
		since = t
	}

	var all chatimport.Export
	for _, p := range fs.Args() {
		e, err := chatimport.Read(p, *source)
		if err != nil {
			fail(err)
		}
		all.Conversations = append(all.Conversations, e.Conversations...)
		all.Notes = append(all.Notes, e.Notes...)
		all.Memories = append(all.Memories, e.Memories...)
		all.Files = append(all.Files, e.Files...)
	}

	var dst chatimport.Importer
	var lister chatimport.Lister
	batch, target := 200, *rootArg
	if *remote != "" {
		r, err := hooks.LoadRemote(*remote, *tokenFile)
		if err != nil {
			fail(err)
		}
		r.SetTimeout(2 * time.Minute)
		dst, lister, batch, target = r, r, 25, *remote // small: a server embedding on a CPU answers in time
	} else {
		mem, err := openMem(*rootArg)
		if err != nil {
			fail(err)
		}
		defer mem.Close()
		dst, lister = mem, mem.Vector
	}
	hooked, err := chatimport.SkipHooked(&all, lister)
	if err != nil {
		fail(err)
	}

	items, rep := chatimport.Items(all, since)
	printImportReport(all.Files, rep, hooked)
	if *dryRun {
		if *verbose {
			showSamples(all, since)
		}
		fmt.Println("dry run: nothing stored")
		return
	}
	if len(items) == 0 {
		fmt.Println("nothing to store")
		return
	}

	started := time.Now()
	added, skipped, err := chatimport.Send(dst, items, batch, func(done, total int) {
		fmt.Fprintf(os.Stderr, "\r%d/%d stored", done, total)
	})
	fmt.Fprintln(os.Stderr)
	if err != nil {
		fail(fmt.Errorf("%w (run it again: what's stored is skipped)", err))
	}
	fmt.Printf("added %d, skipped %d already in %s (%s)\n", added, skipped, target, time.Since(started).Round(time.Second))
}

func printImportReport(files []string, rep chatimport.Report, hooked int) {
	fmt.Println("read:")
	for _, f := range files {
		fmt.Println("  " + f)
	}
	if rep.Conversations > 0 {
		fmt.Printf("chats: %d conversations, %d turns, %d worth keeping", rep.Conversations, rep.Turns, rep.Kept)
		if !rep.First.IsZero() {
			fmt.Printf(" (%s to %s)", rep.First.Local().Format("2006-01-02"), rep.Last.Local().Format("2006-01-02"))
		}
		fmt.Println()
		reasons := make([]string, 0, len(rep.Skipped))
		for r := range rep.Skipped {
			reasons = append(reasons, r)
		}
		sort.Slice(reasons, func(i, j int) bool { return rep.Skipped[reasons[i]] > rep.Skipped[reasons[j]] })
		for _, r := range reasons {
			fmt.Printf("  left out %d: %s\n", rep.Skipped[r], r)
		}
	}
	if hooked > 0 {
		fmt.Printf("  left out %d: already captured by the hook\n", hooked)
	}
	if rep.Notes > 0 {
		fmt.Printf("saved memories and instructions: %d\n", rep.Notes)
	}
	fmt.Printf("to store: %d memories\n", rep.Memories)
}

func showSamples(e chatimport.Export, since time.Time) {
	if len(e.Notes) > 0 {
		fmt.Println("\nsaved memories:")
		seen := map[string]bool{}
		for _, n := range e.Notes {
			if seen[n.Text] {
				continue
			}
			seen[n.Text] = true
			fmt.Printf("  [%s] %s\n", n.Source, oneLineN(n.Text, 140))
		}
	}
	shown := 0
	for _, c := range e.Conversations {
		for _, t := range c.Turns {
			if shown == 5 {
				return
			}
			if !since.IsZero() && t.At.Before(since) {
				continue
			}
			if shown == 0 {
				fmt.Println("\nfirst turns:")
			}
			fmt.Printf("  %s %s: %s\n", t.At.Local().Format("2006-01-02"), c.Source, oneLineN(t.User, 100))
			shown++
		}
	}
}

func oneLineN(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
