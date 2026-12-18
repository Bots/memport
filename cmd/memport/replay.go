package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Bots/memport/internal/hooks"
)

// cmdReplay runs real prompts through the recall hook and reports what
// it would inject, so a ranking change can be checked against real
// conversations before it ships. A Claude Code transcript (.jsonl)
// replays its user prompts as that session, leaving its own turns out
// like the hook does; any other file is one prompt per line.
func cmdReplay(args []string) {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	open := backendFlags(fs)
	save := fs.String("save", "", "write the report here, as a baseline for --compare")
	compare := fs.String("compare", "", "baseline from --save: exit 1 if recall now injects over 10% more")
	verbose := fs.Bool("v", false, "show the injected lines")
	parseFlags(fs, args)
	if fs.NArg() == 0 {
		fail(fmt.Errorf("usage: memport replay <transcript.jsonl|prompts.txt>... [--save FILE] [--compare FILE] [-v]"))
	}
	b := open()
	defer b.Close()

	var rep hooks.ReplayReport
	for _, path := range fs.Args() {
		prompts, skip, err := replayPrompts(path)
		if err != nil {
			fail(err)
		}
		r, err := hooks.Replay(prompts, func(q string) (string, error) {
			return b.RecallContextSkipping(q, 5, hooks.DefaultMinScore, skip)
		})
		if err != nil {
			fail(err)
		}
		rep.Prompts += r.Prompts
		rep.Silent += r.Silent
		rep.Memories += r.Memories
		rep.Wiki += r.Wiki
		rep.Results = append(rep.Results, r.Results...)
	}
	hooks.WriteReplay(os.Stdout, rep, *verbose)

	if *save != "" {
		out, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fail(err)
		}
		if err := os.WriteFile(*save, append(out, '\n'), 0o600); err != nil {
			fail(err)
		}
		fmt.Printf("saved to %s\n", *save)
	}
	if *compare != "" {
		base, err := hooks.LoadReplay(*compare)
		if err != nil {
			fail(err)
		}
		fmt.Println()
		if hooks.CompareReplay(os.Stdout, base, rep) {
			fmt.Printf("regressed: more than %.0f%% more lines than the baseline\n", hooks.ReplayGrowth*100)
			os.Exit(1)
		}
	}
}

// replayPrompts reads prompts from a transcript or a plain list, and
// the source prefix the hook would skip for them.
func replayPrompts(path string) (prompts []string, skip string, err error) {
	if strings.HasSuffix(path, ".jsonl") {
		prompts, err = hooks.Prompts(path)
		return prompts, "hook:claude-code:" + hooks.TranscriptSession(path), err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && !strings.HasPrefix(l, "#") {
			prompts = append(prompts, l)
		}
	}
	return prompts, "", sc.Err()
}
