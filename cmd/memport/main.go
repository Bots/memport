// memport: portable memory for LLMs, CLI.
//
//	memport remember "my favorite editor is neovim"
//	memport recall "what is my favorite editor"
//	memport fact set self timezone MST
//	memport fact get self timezone
//	memport review
//	memport curate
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
	"strconv"
	"strings"

	"github.com/Bots/memport/internal/curator"
	"github.com/Bots/memport/internal/memory"
)

func defaultRoot() string {
	if r := os.Getenv("MEMPORT_HOME"); r != "" {
		return r
	}
	return "~/.memport"
}

func defaultWikiThreshold() int {
	if v := os.Getenv("MEMPORT_WIKI_THRESHOLD"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 0 // Options.WikiThreshold <= 0 means "use router.DefaultWikiLengthThreshold"
}

func openMem(root string) (*memory.PortableMemory, error) {
	return memory.Open(root, memory.Options{
		WikiPath:      os.Getenv("MEMPORT_WIKI_PATH"),
		WikiThreshold: defaultWikiThreshold(),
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
		entity := fs.String("entity", "self", "who/what this is about")
		source := fs.String("source", "cli", "label for where this came from")
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		auto := fs.Bool("auto", false, "automatic capture: store nothing while capture is paused")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport remember \"<text>\""))
		}
		cmdRemember(*rootArg, fs.Arg(0), *entity, *source, *auto)

	case "recall":
		fs := flag.NewFlagSet("recall", flag.ExitOnError)
		topK := fs.Int("top-k", 5, "max matches per tier")
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport recall \"<query>\""))
		}
		cmdRecall(*rootArg, fs.Arg(0), *topK)

	case "fact":
		if len(rest) < 1 {
			fail(fmt.Errorf("usage: memport fact set|get <entity> <key> [value]"))
		}
		switch rest[0] {
		case "set":
			fs := flag.NewFlagSet("fact set", flag.ExitOnError)
			rootArg := fs.String("root", defaultRoot(), "memory root dir")
			parseFlags(fs, rest[1:])
			if fs.NArg() < 3 {
				fail(fmt.Errorf("usage: memport fact set <entity> <key> <value>"))
			}
			cmdFactSet(*rootArg, fs.Arg(0), fs.Arg(1), fs.Arg(2))
		case "get":
			fs := flag.NewFlagSet("fact get", flag.ExitOnError)
			rootArg := fs.String("root", defaultRoot(), "memory root dir")
			parseFlags(fs, rest[1:])
			if fs.NArg() < 2 {
				fail(fmt.Errorf("usage: memport fact get <entity> <key>"))
			}
			cmdFactGet(*rootArg, fs.Arg(0), fs.Arg(1))
		case "delete", "rm":
			fs := flag.NewFlagSet("fact delete", flag.ExitOnError)
			rootArg := fs.String("root", defaultRoot(), "memory root dir")
			parseFlags(fs, rest[1:])
			if fs.NArg() < 2 {
				fail(fmt.Errorf("usage: memport fact delete <entity> <key>"))
			}
			cmdFactDelete(*rootArg, fs.Arg(0), fs.Arg(1))
		default:
			fail(fmt.Errorf("unknown fact subcommand %q (want set|get|delete)", rest[0]))
		}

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

	case "curate":
		fs := flag.NewFlagSet("curate", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		model := fs.String("model", "llama3.2:1b", "Ollama chat model to review with")
		ollamaURL := fs.String("ollama-url", "", "Ollama base URL (default http://localhost:11434)")
		dryRun := fs.Bool("dry-run", false, "report decisions without applying them")
		parseFlags(fs, rest)
		cmdCurate(*rootArg, *ollamaURL, *model, *dryRun)

	case "confirm":
		fs := flag.NewFlagSet("confirm", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		parseFlags(fs, rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport confirm <category>/<slug>"))
		}
		cmdConfirm(*rootArg, fs.Arg(0))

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

	default:
		fmt.Fprintf(os.Stderr, "memport: unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`portable memory for LLMs

usage:
  memport remember "<text>" [--entity E] [--source S] [--auto] [--root PATH]
  memport recall "<query>" [--top-k N] [--root PATH]
  memport fact set <entity> <key> <value> [--root PATH]
  memport fact get <entity> <key> [--root PATH]
  memport fact delete <entity> <key> [--root PATH]
  memport recent [--limit N] [--source PREFIX] [--json] [--root PATH]
  memport forget <id>... | --source <source> [--root PATH]
  memport pause | resume [--root PATH]
  memport reembed [--root PATH]   recompute vectors saved with a different embedding model
  memport scrub [--dry-run] [--wiki] [--json] [--root PATH]   remove secrets already stored
  memport review [--root PATH]
  memport curate [--model NAME] [--ollama-url URL] [--dry-run] [--root PATH]
  memport confirm <category>/<slug> [--root PATH]
  memport stats [--root PATH]
  memport export <path> [--root PATH]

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
set $MEMPORT_WIKI_THRESHOLD to override the character-count cutoff for
flagging a note as wiki-worthy (default 280, a guess not a measurement)

review/curate/confirm: auto-filed wiki pages start at confidence: low and
sit flagged until something looks at them. review lists them. curate runs
a local Ollama chat model (needs it pulled: ollama pull llama3.2:1b) over
each one and promotes/merges/discards/keeps it -- this raises confidence
to at most "medium", never "high". confirm is the human-only path to
"high" confidence.`)
}

func cmdRemember(root, text, entity, source string, auto bool) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	if auto && mem.CapturePaused() {
		printJSON(memory.RememberResult{Stored: false, Reason: "capture paused"})
		return
	}
	result, err := mem.Remember(text, entity, source)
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

func cmdFactSet(root, entity, key, value string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	if err := mem.SetFact(entity, key, value, "manual"); err != nil {
		fail(err)
	}
	fmt.Printf("stored: %s.%s = %s\n", entity, key, value)
}

func cmdFactGet(root, entity, key string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	fact, err := mem.GetFact(entity, key)
	if err != nil {
		fail(err)
	}
	if fact == nil {
		fmt.Fprintf(os.Stderr, "no fact found for %s.%s\n", entity, key)
		os.Exit(1)
	}
	fmt.Println(fact.Value)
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
	fmt.Printf("exported facts + wiki index to %s (vectors.db is binary -- copy %s/vectors.db directly for full portability)\n", path, mem.Root)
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

func cmdCurate(root, ollamaURL, model string, dryRun bool) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
	chat := curator.NewChatClient(ollamaURL, model)
	outcomes, err := mem.Curate(chat, dryRun)
	if err != nil {
		fail(err)
	}
	if len(outcomes) == 0 {
		fmt.Println("nothing waiting for review")
		return
	}
	printJSON(outcomes)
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
