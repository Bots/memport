package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Bots/memport/internal/distill"
	"github.com/Bots/memport/internal/hooks"
)

// defaultDistillCmd runs Claude Code's cheapest model with no tools, no
// MCP servers and no saved session: it only reads the prompt and answers.
const defaultDistillCmd = `claude -p --model haiku --tools "" --strict-mcp-config --no-session-persistence`

func cmdDistill(args []string) {
	fs := flag.NewFlagSet("distill", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	remote := fs.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL instead of a local root (env MEMPORT_REMOTE)")
	tokenFile := fs.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "API token file for --remote; a capture token can't store facts (env MEMPORT_TOKEN_FILE)")
	command := fs.String("cmd", envOr("MEMPORT_DISTILL_CMD", defaultDistillCmd), "shell command that reads a prompt on stdin and prints the answer (env MEMPORT_DISTILL_CMD)")
	limit := fs.Int("limit", 5, "distill at most this many sessions this run")
	quiet := fs.Duration("quiet", 2*time.Hour, "skip sessions with a turn this recent; they're still going")
	dryRun := fs.Bool("dry-run", false, "print the facts without storing them")
	statePath := fs.String("state", "", "progress file (default: memport/distilled.json in the user config dir)")
	parseFlags(fs, args)

	var st distill.Store
	target := *rootArg
	if *remote != "" {
		r, err := hooks.LoadRemote(*remote, *tokenFile)
		if err != nil {
			fail(err)
		}
		r.SetTimeout(2 * time.Minute)
		st, target = r, *remote
	} else {
		mem, err := openMem(*rootArg)
		if err != nil {
			fail(err)
		}
		defer mem.Close()
		st = mem
	}

	if *statePath == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			fail(err)
		}
		*statePath = filepath.Join(dir, "memport", "distilled.json")
	}
	state, err := loadDistillState(*statePath)
	if err != nil {
		fail(err)
	}
	if state[target] == nil {
		state[target] = map[string]int64{}
	}
	done := state[target]

	sessions, err := distill.Pending(st, done, *quiet, time.Now())
	if err != nil {
		fail(err)
	}
	waiting := len(sessions)
	if len(sessions) > *limit {
		sessions = sessions[:*limit]
	}
	if len(sessions) == 0 {
		fmt.Println("nothing new to distill")
		return
	}

	rep, runErr := distill.Run(st, sessions, shellExtractor(*command), *dryRun, os.Stdout, done)
	if !*dryRun {
		if err := saveDistillState(*statePath, state); err != nil {
			fail(err)
		}
	}
	fmt.Printf("\n%d sessions, %d requests: %d facts", rep.Sessions, rep.Batches, rep.Found)
	if *dryRun {
		fmt.Print(" (dry run, nothing stored)")
	} else {
		fmt.Printf(", %d new to the store", rep.Stored)
	}
	fmt.Printf(". %d sessions still waiting.\n", waiting-rep.Sessions)
	if runErr != nil {
		fail(runErr)
	}
}

// shellExtractor runs command with the prompt on stdin, in an empty
// directory (no project instructions get loaded) and with memport's own
// hooks switched off, so the request isn't itself captured.
func shellExtractor(command string) distill.Extractor {
	return func(prompt string) (string, error) {
		dir, err := os.MkdirTemp("", "memport-distill-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), NoHooksEnv+"=1")
		cmd.Stdin = bytes.NewBufferString(prompt)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("%s: %w: %s", command, err, oneLine(errOut.String(), 300))
		}
		return out.String(), nil
	}
}

// loadDistillState reads progress: per store, per session source, the
// last turn id distilled.
func loadDistillState(path string) (map[string]map[string]int64, error) {
	state := map[string]map[string]int64{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	return state, json.Unmarshal(b, &state)
}

func saveDistillState(path string, state map[string]map[string]int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
