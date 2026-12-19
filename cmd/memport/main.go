// memport: portable memory for LLMs, CLI.
//
//	memport remember "my favorite editor is neovim"
//	memport recall "what is my favorite editor"
//	memport review
//	memport confirm queries/some-page-slug
//	memport stats
//	memport export backup.json
//	memport recent / forget 123 / pause / resume
//	memport hooks install claude-code
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/version"
)

func defaultRoot() string {
	if r := os.Getenv("MEMPORT_HOME"); r != "" {
		return r
	}
	return "~/.memport"
}

func openMem(root string) (*memory.PortableMemory, error) {
	return memory.Open(root, memory.Options{
		WikiPath: os.Getenv("MEMPORT_WIKI_PATH"),
	})
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "memport:", err)
	os.Exit(1)
}

// parseFlags reorders args so flags work regardless of position before
// handing them to fs.Parse. flag.FlagSet.Parse stops at the first
// non-flag token by design (so `go test ./... -v` passes -v to the
// test binary, not go test itself) -- but for a CLI where the natural
// phrasing is `memport remember "<text>" --root PATH`, that means a
// trailing --root is silently never parsed and the default root is
// used instead, with no error. Define every flag on fs FIRST, then
// call parseFlags, never fs.Parse directly.
func parseFlags(fs *flag.FlagSet, args []string) error {
	var flagsOut, positional []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			positional = append(positional, tok)
			continue
		}
		name := strings.TrimLeft(tok, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			flagsOut = append(flagsOut, tok) // --name=value: self-contained, no lookahead needed
			continue
		}
		isBool := false
		if fl := fs.Lookup(name); fl != nil {
			if bv, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok {
				isBool = bv.IsBoolFlag()
			}
		}
		if isBool || i+1 >= len(args) {
			flagsOut = append(flagsOut, tok)
			continue
		}
		flagsOut = append(flagsOut, tok, args[i+1])
		i++
	}
	return fs.Parse(append(flagsOut, positional...))
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	rest := os.Args[2:]

	switch cmd {
	case "remember":
		fs := flag.NewFlagSet("remember", flag.ExitOnError)
		fs.String("entity", "", "ignored; kept so older scripts don't break")
		source := fs.String("source", "cli", "label for where this came from")
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		auto := fs.Bool("auto", false, "automatic capture: store nothing while capture is paused")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport remember \"<text>\""))
		}
		cmdRemember(*rootArg, fs.Arg(0), *source, *auto)

	case "recall":
		fs := flag.NewFlagSet("recall", flag.ExitOnError)
		topK := fs.Int("top-k", 5, "max matches per tier")
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport recall \"<query>\""))
		}
		cmdRecall(*rootArg, fs.Arg(0), *topK)

	case "stats":
		fs := flag.NewFlagSet("stats", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		cmdStats(*rootArg)

	case "export":
		fs := flag.NewFlagSet("export", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport export <path>"))
		}
		cmdExport(*rootArg, fs.Arg(0))

	case "review":
		fs := flag.NewFlagSet("review", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		cmdReview(*rootArg)

	case "confirm":
		fs := flag.NewFlagSet("confirm", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport confirm <category>/<slug>"))
		}
		cmdConfirm(*rootArg, fs.Arg(0))

	case "push":
		cmdPush(rest)
	case "import":
		cmdImport(rest)
	case "distill":
		cmdDistill(rest)
	case "replay":
		cmdReplay(rest)
	case "prune":
		cmdPrune(rest)
	case "doctor":
		cmdDoctor(rest)
	case "trash":
		cmdTrash(rest)
	case "restore":
		cmdRestore(rest)
	case "recent":
		cmdRecent(rest)
	case "forget":
		cmdForget(rest)
	case "pause":
		cmdPause(rest, true)
	case "resume":
		cmdPause(rest, false)
	case "scrub":
		cmdScrub(rest)
	case "reembed":
		cmdReembed(rest)
	case "hook":
		cmdHook(rest)
	case "hooks":
		cmdHooks(rest)

	case "-h", "--help", "help":
		printUsage()

	case "--version", "version":
		fmt.Println("memport " + version.String())

	default:
		fmt.Fprintf(os.Stderr, "memport: unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`portable memory for LLMs

usage:
  memport remember "<text>" [--source S] [--auto] [--root PATH]
  memport recall "<query>" [--top-k N] [--root PATH]
  memport recent [--limit N] [--source PREFIX] [--json] [--root PATH]
  memport forget <id>... | --source <source> [--root PATH]
  memport pause | resume [--root PATH]
  memport reembed [--root PATH]   recompute vectors saved with a different embedding model
  memport scrub [--dry-run] [--wiki] [--json] [--root PATH]   remove secrets already stored
  memport review [--root PATH]
  memport confirm <category>/<slug> [--root PATH]
  memport stats [--root PATH]
  memport --version
  memport export <path> [--root PATH]
  memport push --remote URL --token-file FILE [--root PATH] [--dry-run]
  memport import <chatgpt.zip|claude.zip|MyActivity.json|transcripts/|memories.txt>... [--dry-run] [--since DATE] [--remote URL --token-file FILE]
  memport doctor                           check how agents here reach memport
  memport distill [--dry-run] [--limit N] [--cmd CMD] [--remote URL --token-file FILE]
                                           turn captured chats into short facts (runs claude -p)
  memport replay <transcript.jsonl|prompts.txt>... [--save FILE] [--compare FILE] [-v]
                                           what the recall hook would inject for real prompts
  memport prune [--dry-run] [--root PATH | --remote URL --token-file FILE]
                                           trash old captures today's filters would skip
  memport trash [--log] [--root PATH]      forgotten memories, restorable for 7 days
  memport restore <id>... [--root PATH]

automatic memory (agents call these; you run install once):
  memport hooks install|uninstall claude-code [--settings FILE] [--root PATH] [--dry-run]
  memport hooks install|uninstall hermes [--dry-run]
  memport hook capture [--source S] [--root PATH]    turn text on stdin
  memport hook recall [--top-k N] [--min-score F]     prompt on stdin, context on stdout
  memport hook claude-code prompt|stop|pre-compact    Claude Code hook payload on stdin

secrets (API keys, tokens, passwords, private keys) are scrubbed before
anything is stored (scrub cleans data stored before that). pause stops automatic capture (hooks, --auto, agents'
own MCP saves); recall and storing by hand keep working.

root defaults to $MEMPORT_HOME or ~/.memport
set $MEMPORT_WIKI_PATH to point the wiki tier at an existing directory
(e.g. a real Obsidian vault) instead of <root>/wiki
recall searches the wiki too, but memport never writes pages on its own:
the wiki holds the notes you keep. review lists pages that older
versions filed automatically; confirm marks one as checked by you.`)
}

func cmdRemember(root, text, source string, auto bool) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	if auto && mem.CapturePaused() {
		printJSON(memory.RememberResult{Stored: false, Reason: "capture paused"})
		return
	}
	result, err := mem.Remember(text, source)
	if err != nil {
		fail(err)
	}
	printJSON(result)
}

func cmdRecall(root, query string, topK int) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	result, err := mem.Recall(query, topK)
	if err != nil {
		fail(err)
	}
	fmt.Println(result.AsText())
}

func cmdStats(root string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	stats, err := mem.Stats()
	if err != nil {
		fail(err)
	}
	printJSON(stats)
}

func cmdExport(root, path string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()

	b, err := mem.Export()
	if err != nil {
		fail(err)
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("exported %d memories to %s (the wiki is plain markdown: copy its folder directly)\n", len(b.Memories), path)
}

func printJSON(v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fail(err)
	}
	fmt.Println(string(data))
}

func cmdReview(root string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	pending, err := mem.Review()
	if err != nil {
		fail(err)
	}
	if len(pending) == 0 {
		fmt.Println("nothing waiting for review")
		return
	}
	for _, p := range pending {
		conf := p.Confidence
		if conf == "" {
			conf = "(none)"
		}
		fmt.Printf("%s/%s  confidence=%s  age=%dd  %q\n", p.Category, p.Slug, conf, p.AgeDays, p.Title)
	}
}

func cmdConfirm(root, target string) {
	parts := strings.SplitN(target, "/", 2)
	if len(parts) != 2 {
		fail(fmt.Errorf("usage: memport confirm <category>/<slug>, got %q", target))
	}
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	if err := mem.Confirm(parts[0], parts[1]); err != nil {
		fail(err)
	}
	fmt.Printf("confirmed: %s (confidence now high)\n", target)
}

// pushBatch: memories per request. Small, so a server embedding them on
// a CPU answers well within the timeout.
const pushBatch = 25

// cmdPush copies this machine's memories to a memport-web server,
// keeping each one's source and date. The server skips what it already
// has, so running it again only sends what's new.
func cmdPush(args []string) {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir to copy from")
	remote := fs.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL (env MEMPORT_REMOTE)")
	tokenFile := fs.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "file holding a full-access API token (env MEMPORT_TOKEN_FILE)")
	dryRun := fs.Bool("dry-run", false, "say how many memories would be sent, send nothing")
	parseFlags(fs, args)
	if *remote == "" {
		fail(fmt.Errorf("usage: memport push --remote URL --token-file FILE [--root PATH] [--dry-run]"))
	}
	r, err := hooks.LoadRemote(*remote, *tokenFile)
	if err != nil {
		fail(err)
	}
	r.SetTimeout(2 * time.Minute)
	mem, err := openMem(*rootArg)
	if err != nil {
		fail(err)
	}
	b, err := mem.Export()
	mem.Close()
	if err != nil {
		fail(err)
	}
	if *dryRun {
		fmt.Printf("would send %d memories from %s to %s (the server skips ones it has)\n", len(b.Memories), *rootArg, *remote)
		return
	}
	var added, skipped int
	for i := 0; i < len(b.Memories); i += pushBatch {
		end := min(i+pushBatch, len(b.Memories))
		res, err := r.Import(b.Memories[i:end])
		if err != nil {
			fail(fmt.Errorf("after %d added: %w", added, err))
		}
		added += res.Added
		skipped += res.Skipped
		fmt.Fprintf(os.Stderr, "\r%d/%d sent", end, len(b.Memories))
	}
	fmt.Fprintln(os.Stderr)
	fmt.Printf("added %d, skipped %d already on %s\n", added, skipped, *remote)
}
