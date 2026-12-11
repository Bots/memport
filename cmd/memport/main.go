// memport: portable memory for LLMs, CLI.
//
//	memport remember "my favorite editor is neovim"
//	memport recall "what is my favorite editor"
//	memport fact set self timezone MST
//	memport fact get self timezone
//	memport stats
//	memport export backup.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/Bots/memport/internal/memory"
)

func defaultRoot() string {
	if r := os.Getenv("MEMPORT_HOME"); r != "" {
		return r
	}
	return "~/.memport"
}

func openMem(root string) (*memory.PortableMemory, error) {
	return memory.Open(root, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "memport:", err)
	os.Exit(1)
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
		fs.Parse(rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport remember \"<text>\""))
		}
		cmdRemember(*rootArg, fs.Arg(0), *entity, *source)

	case "recall":
		fs := flag.NewFlagSet("recall", flag.ExitOnError)
		topK := fs.Int("top-k", 5, "max matches per tier")
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		fs.Parse(rest)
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
			fs.Parse(rest[1:])
			if fs.NArg() < 3 {
				fail(fmt.Errorf("usage: memport fact set <entity> <key> <value>"))
			}
			cmdFactSet(*rootArg, fs.Arg(0), fs.Arg(1), fs.Arg(2))
		case "get":
			fs := flag.NewFlagSet("fact get", flag.ExitOnError)
			rootArg := fs.String("root", defaultRoot(), "memory root dir")
			fs.Parse(rest[1:])
			if fs.NArg() < 2 {
				fail(fmt.Errorf("usage: memport fact get <entity> <key>"))
			}
			cmdFactGet(*rootArg, fs.Arg(0), fs.Arg(1))
		default:
			fail(fmt.Errorf("unknown fact subcommand %q (want set|get)", rest[0]))
		}

	case "stats":
		fs := flag.NewFlagSet("stats", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		fs.Parse(rest)
		cmdStats(*rootArg)

	case "export":
		fs := flag.NewFlagSet("export", flag.ExitOnError)
		rootArg := fs.String("root", defaultRoot(), "memory root dir")
		fs.Parse(rest)
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: memport export <path>"))
		}
		cmdExport(*rootArg, fs.Arg(0))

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
  memport remember "<text>" [--entity E] [--source S] [--root PATH]
  memport recall "<query>" [--top-k N] [--root PATH]
  memport fact set <entity> <key> <value> [--root PATH]
  memport fact get <entity> <key> [--root PATH]
  memport stats [--root PATH]
  memport export <path> [--root PATH]

root defaults to $MEMPORT_HOME or ~/.memport
set $MEMPORT_WIKI_PATH to point the wiki tier at an existing directory
(e.g. a real Obsidian vault) instead of <root>/wiki`)
}

func cmdRemember(root, text, entity, source string) {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	defer mem.Close()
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

	type factEntry struct {
		Entity  string  `json:"entity"`
		Key     string  `json:"key"`
		Value   string  `json:"value"`
		Source  string  `json:"source"`
		Updated float64 `json:"updated"`
	}
	type bundle struct {
		Facts            []factEntry `json:"facts"`
		VectorChunkCount int         `json:"vector_chunk_count"`
		WikiPageCount    int         `json:"wiki_page_count"`
		Root             string      `json:"root"`
	}

	entities, err := mem.Structured.AllEntities()
	if err != nil {
		fail(err)
	}
	var facts []factEntry
	for _, e := range entities {
		fl, err := mem.Structured.EntityFacts(e)
		if err != nil {
			fail(err)
		}
		for _, f := range fl {
			facts = append(facts, factEntry{
				Entity: f.Entity, Key: f.Key, Value: f.Value,
				Source: f.Source, Updated: float64(f.Updated.UnixNano()) / 1e9,
			})
		}
	}
	vecCount, err := mem.Vector.Count()
	if err != nil {
		fail(err)
	}
	pages, err := mem.Wiki.ListPages()
	if err != nil {
		fail(err)
	}

	b := bundle{Facts: facts, VectorChunkCount: vecCount, WikiPageCount: len(pages), Root: mem.Root}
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
