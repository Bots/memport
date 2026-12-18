package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Bots/memport/integrations"
	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/vectorstore"
)

// ---- recent / forget / pause --------------------------------------

func cmdRecent(args []string) {
	fs := flag.NewFlagSet("recent", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	limit := fs.Int("limit", 20, "how many to list")
	source := fs.String("source", "", "only sources starting with this, e.g. hook: or hermes:")
	asJSON := fs.Bool("json", false, "print JSON")
	parseFlags(fs, args)
	mem := mustOpen(*rootArg)
	defer mem.Close()
	hits, err := mem.Recent(*limit, *source)
	if err != nil {
		fail(err)
	}
	if *asJSON {
		printJSON(hits)
		return
	}
	if len(hits) == 0 {
		fmt.Println("(nothing stored yet)")
		return
	}
	for _, h := range hits {
		text := strings.Join(strings.Fields(h.Text), " ")
		if len(text) > 140 {
			text = text[:140] + "..."
		}
		fmt.Printf("#%-6d %s  %s\n        %s\n", h.ID, h.Created.Format("2006-01-02 15:04"), h.Source, text)
	}
	if paused := mem.CapturePaused(); paused {
		fmt.Println("\nautomatic capture is paused (memport resume to turn it back on)")
	}
}

func cmdForget(args []string) {
	fs := flag.NewFlagSet("forget", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	source := fs.String("source", "", "forget every memory stored under this exact source")
	parseFlags(fs, args)
	if *source == "" && fs.NArg() == 0 {
		fail(fmt.Errorf("usage: memport forget <id>... | memport forget --source <source>   (ids: memport recent)"))
	}
	mem := mustOpen(*rootArg)
	defer mem.Close()
	if *source != "" {
		n, err := mem.ForgetSourceBy(*source, "cli")
		if err != nil {
			fail(err)
		}
		fmt.Printf("forgot %d memories from %s (in the trash for %d days: memport trash)\n", n, *source, vectorstore.TrashDays)
	}
	missing := false
	for _, a := range fs.Args() {
		id, err := strconv.ParseInt(strings.TrimPrefix(a, "#"), 10, 64)
		if err != nil {
			fail(fmt.Errorf("not a memory id: %q", a))
		}
		ok, err := mem.ForgetBy(id, "cli")
		if err != nil {
			fail(err)
		}
		if ok {
			fmt.Printf("forgot #%d (restore within %d days: memport restore %d)\n", id, vectorstore.TrashDays, id)
		} else {
			fmt.Fprintf(os.Stderr, "memport: no memory #%d\n", id)
			missing = true
		}
	}
	if missing {
		os.Exit(1)
	}
}

// cmdPrune applies the current capture filters to stored captures, on
// a local root or (with --remote, or MEMPORT_REMOTE) a server.
func cmdPrune(args []string) {
	fs := flag.NewFlagSet("prune", flag.ExitOnError)
	rootArg := fs.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	remote := fs.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL (env MEMPORT_REMOTE)")
	tokenFile := fs.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "file holding a full-access API token (env MEMPORT_TOKEN_FILE)")
	dryRun := fs.Bool("dry-run", false, "list what would go, change nothing")
	parseFlags(fs, args)
	var pruned []hooks.Pruned
	where := ""
	if *remote != "" && *rootArg == "" {
		r, err := hooks.LoadRemote(*remote, *tokenFile)
		if err != nil {
			fail(err)
		}
		r.SetTimeout(2 * time.Minute)
		if pruned, err = r.Prune(*dryRun); err != nil {
			fail(err)
		}
		where = *remote
	} else {
		root := *rootArg
		if root == "" {
			root = defaultRoot()
		}
		mem := mustOpen(root)
		defer mem.Close()
		var err error
		if pruned, err = hooks.Prune(mem, *dryRun); err != nil {
			fail(err)
		}
		where = root
	}
	for _, p := range pruned {
		fmt.Printf("#%d  %s  (%s)\n    %s\n", p.ID, p.Reason, p.Source, p.Preview)
	}
	switch {
	case len(pruned) == 0:
		fmt.Printf("nothing to prune on %s\n", where)
	case *dryRun:
		fmt.Printf("would move %d captures on %s to the trash (run without --dry-run to do it)\n", len(pruned), where)
	default:
		fmt.Printf("moved %d captures on %s to the trash (restorable for %d days)\n", len(pruned), where, vectorstore.TrashDays)
	}
}

// cmdTrash lists forgotten memories that can still be restored, and
// with --log the forget log.
func cmdTrash(args []string) {
	fs := flag.NewFlagSet("trash", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	showLog := fs.Bool("log", false, "show the forget log (forgets, restores, purges) instead")
	parseFlags(fs, args)
	mem := mustOpen(*rootArg)
	defer mem.Close()
	if *showLog {
		entries, err := mem.ForgetLog(100)
		if err != nil {
			fail(err)
		}
		for _, e := range entries {
			by := ""
			if e.By != "" {
				by = " by " + e.By
			}
			fmt.Printf("%s  %-8s #%d%s  %s\n    %s\n", e.At.Format("2006-01-02 15:04"), e.Action, e.ChunkID, by, e.Source, oneLine(e.Preview, 100))
		}
		return
	}
	items, err := mem.Trash()
	if err != nil {
		fail(err)
	}
	if len(items) == 0 {
		fmt.Println("the trash is empty")
		return
	}
	for _, t := range items {
		by := ""
		if t.DeletedBy != "" {
			by = " by " + t.DeletedBy
		}
		fmt.Printf("#%d  forgotten %s%s  (%s)\n    %s\n", t.ID, t.DeletedAt.Format("2006-01-02 15:04"), by, t.Source, oneLine(t.Text, 160))
	}
	fmt.Printf("restore with: memport restore <id>  (each is deleted for good %d days after it was forgotten)\n", vectorstore.TrashDays)
}

func cmdRestore(args []string) {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	parseFlags(fs, args)
	if fs.NArg() == 0 {
		fail(fmt.Errorf("usage: memport restore <id>...   (ids: memport trash)"))
	}
	mem := mustOpen(*rootArg)
	defer mem.Close()
	missing := false
	for _, a := range fs.Args() {
		id, err := strconv.ParseInt(strings.TrimPrefix(a, "#"), 10, 64)
		if err != nil {
			fail(fmt.Errorf("not a memory id: %q", a))
		}
		ok, err := mem.Restore(id, "cli")
		if err != nil {
			fail(err)
		}
		if ok {
			fmt.Printf("restored #%d\n", id)
		} else {
			fmt.Fprintf(os.Stderr, "memport: #%d isn't in the trash\n", id)
			missing = true
		}
	}
	if missing {
		os.Exit(1)
	}
}

// oneLine squeezes whitespace and cuts s to about n bytes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n] + "..."
}

func cmdPause(args []string, paused bool) {
	fs := flag.NewFlagSet("pause", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	parseFlags(fs, args)
	mem := mustOpen(*rootArg)
	defer mem.Close()
	if err := mem.SetCapturePaused(paused); err != nil {
		fail(err)
	}
	if paused {
		fmt.Println("automatic capture paused: agent hooks and agents' own saves store nothing until `memport resume`.")
		fmt.Println("recall still works, and you can still store things by hand.")
	} else {
		fmt.Println("automatic capture resumed.")
	}
}

func mustOpen(root string) *memory.PortableMemory {
	mem, err := openMem(root)
	if err != nil {
		fail(err)
	}
	return mem
}

// ---- memport hook ... (called by agents) --------------------------

// hookFail logs and exits 0: a memory hiccup must never break or
// block the agent's turn.
func hookFail(err error) {
	fmt.Fprintln(os.Stderr, "memport hook:", err)
	os.Exit(0)
}

func readStdin() string {
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 10<<20))
	if err != nil {
		hookFail(err)
	}
	return string(b)
}

// hookBackend is where a hook's memory lives: a local root, or a
// memport-web server reached with an API token.
type hookBackend interface {
	Capture(text, source string) (hooks.CaptureResult, error)
	RecallContextSkipping(query string, topK int, minScore float32, skipSource string) (string, error)
	Close() error
}

type localBackend struct{ mem *memory.PortableMemory }

func (l localBackend) Capture(text, source string) (hooks.CaptureResult, error) {
	return hooks.Capture(l.mem, text, source)
}
func (l localBackend) RecallContextSkipping(q string, k int, min float32, skip string) (string, error) {
	return hooks.RecallContextSkipping(l.mem, q, k, min, skip)
}
func (l localBackend) Close() error { return l.mem.Close() }

type remoteBackend struct{ *hooks.Remote }

func (remoteBackend) Close() error { return nil }

// backendFlags adds --root, --remote and --token-file to a hook
// command. MEMPORT_REMOTE and MEMPORT_TOKEN_FILE are the defaults, so
// an agent can be pointed at a server through its environment alone.
func backendFlags(fs *flag.FlagSet) func() hookBackend {
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	remote := fs.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL instead of a local root (env MEMPORT_REMOTE)")
	tokenFile := fs.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "file holding the API token for --remote (env MEMPORT_TOKEN_FILE)")
	return func() hookBackend {
		if *remote != "" {
			r, err := hooks.LoadRemote(*remote, *tokenFile)
			if err != nil {
				hookFail(err)
			}
			r.SetWiki(os.Getenv("MEMPORT_WIKI_PATH")) // this machine's notes, next to the server's memories
			return remoteBackend{r}
		}
		mem, err := openMem(*rootArg)
		if err != nil {
			hookFail(err)
		}
		return localBackend{mem}
	}
}

// NoHooksEnv turns the hook commands into no-ops. memport distill sets
// it for the claude -p it runs, so that conversation isn't captured and
// gets no recall of its own.
const NoHooksEnv = "MEMPORT_NO_HOOKS"

func cmdHook(args []string) {
	if os.Getenv(NoHooksEnv) != "" {
		io.Copy(io.Discard, os.Stdin)
		return
	}
	if len(args) < 1 {
		fail(fmt.Errorf("usage: memport hook capture|recall|claude-code <event>"))
	}
	switch args[0] {
	case "capture":
		fs := flag.NewFlagSet("hook capture", flag.ExitOnError)
		open := backendFlags(fs)
		source := fs.String("source", "hook", "where this came from, e.g. agent:<session>")
		fs.String("entity", "", "ignored; kept so older hook configs don't break")
		parseFlags(fs, args[1:])
		text := readStdin()
		b := open()
		defer b.Close()
		if _, err := b.Capture(text, *source); err != nil {
			hookFail(err)
		}

	case "recall":
		fs := flag.NewFlagSet("hook recall", flag.ExitOnError)
		open := backendFlags(fs)
		topK := fs.Int("top-k", 5, "max matches per tier")
		minScore := fs.Float64("min-score", hooks.DefaultMinScore, "drop vector hits scoring below this")
		skip := fs.String("skip-source", "", "leave out memories whose source starts with this (the agent's own session)")
		parseFlags(fs, args[1:])
		query := readStdin()
		b := open()
		defer b.Close()
		out, err := b.RecallContextSkipping(query, *topK, float32(*minScore), *skip)
		if err != nil {
			hookFail(err)
		}
		if out != "" {
			fmt.Println(out)
		}

	case "claude-code":
		cmdHookClaude(args[1:])

	default:
		fail(fmt.Errorf("unknown hook %q (want capture|recall|claude-code)", args[0]))
	}
}

// cmdHookClaude handles Claude Code's hook events. Claude Code sends
// a JSON payload on stdin; for UserPromptSubmit, whatever we print is
// added to the model's context.
func cmdHookClaude(args []string) {
	fs := flag.NewFlagSet("hook claude-code", flag.ExitOnError)
	open := backendFlags(fs)
	parseFlags(fs, args)
	if fs.NArg() < 1 {
		fail(fmt.Errorf("usage: memport hook claude-code prompt|stop|pre-compact"))
	}
	event := fs.Arg(0)
	in, err := hooks.ReadClaudeInput(os.Stdin)
	if err != nil {
		hookFail(fmt.Errorf("reading Claude Code payload: %w", err))
	}
	source := "hook:claude-code:" + in.SessionID

	switch event {
	case "prompt":
		b := open()
		defer b.Close()
		skip := ""
		if in.SessionID != "" {
			skip = source // this session's turns and its pre-compact archive
		}
		out, err := b.RecallContextSkipping(in.Prompt, 5, hooks.DefaultMinScore, skip)
		if err != nil {
			hookFail(err)
		}
		if out != "" {
			fmt.Println(out)
		}

	case "stop":
		if in.StopHookActive {
			return // Claude is continuing because of a stop hook; that turn is captured when it really ends
		}
		user, assistant, err := hooks.LastTurn(in.TranscriptPath)
		if err != nil {
			hookFail(err)
		}
		if strings.TrimSpace(in.LastAssistantMessage) != "" {
			assistant = in.LastAssistantMessage
		}
		capture(open, hooks.Turn(user, assistant), source)

	case "pre-compact":
		tail, err := hooks.Tail(in.TranscriptPath, 6)
		if err != nil {
			hookFail(err)
		}
		capture(open, tail, source+":pre-compact")

	default:
		fail(fmt.Errorf("unknown Claude Code event %q (want prompt|stop|pre-compact)", event))
	}
}

func capture(open func() hookBackend, text, source string) {
	b := open()
	defer b.Close()
	if _, err := b.Capture(text, source); err != nil {
		hookFail(err)
	}
}

// ---- memport hooks install|uninstall ------------------------------

func cmdHooks(args []string) {
	if len(args) < 2 || (args[0] != "install" && args[0] != "uninstall") {
		fail(fmt.Errorf("usage: memport hooks install|uninstall claude-code|hermes [--root DIR | --remote URL --token-file FILE] [--dry-run]"))
	}
	install := args[0] == "install"
	fs := flag.NewFlagSet("hooks", flag.ExitOnError)
	rootArg := fs.String("root", "", "memory root to bake into the hooks (default: $MEMPORT_HOME or ~/.memport at run time)")
	remote := fs.String("remote", "", "send memory to this memport-web server instead of a local root")
	tokenFile := fs.String("token-file", "", "with --remote: file holding an API token (chmod 600)")
	noCheck := fs.Bool("no-check", false, "with --remote: don't test the connection first")
	settingsPath := fs.String("settings", "", "Claude Code settings file (default ~/.claude/settings.json)")
	dryRun := fs.Bool("dry-run", false, "print what would be written, change nothing")
	parseFlags(fs, args[2:])
	home, err := os.UserHomeDir()
	if err != nil {
		fail(err)
	}

	target := hooks.Target{Root: *rootArg}
	if install && *remote != "" {
		if *rootArg != "" {
			fail(fmt.Errorf("--root and --remote don't mix: pick a local root or a server"))
		}
		tf, err := filepath.Abs(*tokenFile)
		if *tokenFile == "" || err != nil {
			fail(fmt.Errorf("--remote needs --token-file: save a token from the server's Account page in a file only you can read"))
		}
		r, err := hooks.LoadRemote(*remote, tf)
		if err != nil {
			fail(err)
		}
		if hooks.TokenFileTooOpen(tf) {
			fail(fmt.Errorf("%s is readable by other users; run: chmod 600 %s", tf, hooks.ShellQuote(tf)))
		}
		if !*noCheck && !*dryRun {
			if err := r.Check(); err != nil {
				fail(fmt.Errorf("connection check failed: %w", err))
			}
			fmt.Printf("connected to %s\n", strings.TrimRight(*remote, "/"))
			// a full token can read and delete everything; hooks only
			// capture and recall, which a capture token covers
			if _, err := r.Stats(); err == nil {
				fmt.Println("note: this is a full token. Hooks only need a capture token (Account page, scope \"capture\"),\n      which can't read or delete your memory if this machine or file leaks.")
			}
		}
		target = hooks.Target{Remote: strings.TrimRight(*remote, "/"), TokenFile: tf}
	}

	switch args[1] {
	case "claude-code":
		path := *settingsPath
		if path == "" {
			path = filepath.Join(home, ".claude", "settings.json")
		}
		binary, err := os.Executable()
		if err != nil {
			fail(err)
		}
		if binary, err = filepath.EvalSymlinks(binary); err != nil {
			fail(err)
		}
		old, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			fail(err)
		}
		updated, err := hooks.UpdateClaudeSettings(old, binary, target, install)
		if err != nil {
			fail(err)
		}
		if *dryRun {
			fmt.Printf("# would write %s:\n%s", path, updated)
			return
		}
		backup, err := hooks.WriteFileWithBackup(path, updated)
		if err != nil {
			fail(err)
		}
		if backup != "" {
			fmt.Printf("previous settings saved to %s\n", backup)
		}
		if install {
			fmt.Printf("memport hooks added to %s:\n", path)
			fmt.Println("  UserPromptSubmit  recall relevant memories into context")
			fmt.Println("  Stop              capture the turn")
			fmt.Println("  PreCompact        archive the transcript tail")
			fmt.Println("new Claude Code sessions pick them up (check with /hooks).")
		} else {
			fmt.Printf("memport hooks removed from %s\n", path)
		}

	case "hermes":
		if target.Remote != "" {
			fail(fmt.Errorf("for Hermes, install normally and set MEMPORT_REMOTE and MEMPORT_TOKEN_FILE in %s", filepath.Join(hermesHome(home), ".env")))
		}
		hh := hermesHome(home)
		dir := filepath.Join(hh, "plugins", "memport")
		hermesBin, _ := exec.LookPath("hermes")
		if !install {
			if *dryRun {
				fmt.Printf("# would remove %s\n", dir)
				if hermesBin != "" {
					fmt.Println("# would unset memory.provider if it is memport")
				}
				return
			}
			if err := os.RemoveAll(dir); err != nil {
				fail(err)
			}
			fmt.Printf("removed %s\n", dir)
			switch {
			case hermesBin == "":
				fmt.Println("also run: hermes config unset memory.provider")
			case hermesConfig(hermesBin, hh, "get", "memory.provider") == "memport":
				if _, err := hermesConfigErr(hermesBin, hh, "unset", "memory.provider"); err != nil {
					fmt.Printf("couldn't reset Hermes's memory provider (%v); run: hermes config unset memory.provider\n", err)
				} else {
					fmt.Println("Hermes's memory provider is back to its default; restart Hermes")
				}
			}
			return
		}
		files, _ := iofs.Glob(integrations.Hermes, "hermes/memport/*")
		if *dryRun {
			for _, f := range files {
				fmt.Printf("# would write %s\n", filepath.Join(dir, filepath.Base(f)))
			}
			if hermesBin != "" {
				fmt.Println("# would run: hermes config set memory.provider memport")
			}
			return
		}
		if _, err := os.Stat(dir); err == nil {
			// outside plugins/, so Hermes doesn't load the old copy as a second plugin
			backup := filepath.Join(hh, "memport-plugin.bak-"+time.Now().Format("20060102-150405"))
			if err := os.Rename(dir, backup); err != nil {
				fail(err)
			}
			fmt.Printf("previous plugin moved to %s\n", backup)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail(err)
		}
		for _, f := range files {
			data, err := integrations.Hermes.ReadFile(f)
			if err != nil {
				fail(err)
			}
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), data, 0o644); err != nil {
				fail(err)
			}
		}
		fmt.Printf("Hermes plugin written to %s\n", dir)
		if hermesBin == "" {
			fmt.Println("next: hermes config set memory.provider memport   (then restart Hermes)")
			return
		}
		prev := hermesConfig(hermesBin, hh, "get", "memory.provider")
		if prev == "memport" {
			fmt.Println("Hermes already uses memport as its memory provider; restart Hermes to load the new plugin")
			return
		}
		if _, err := hermesConfigErr(hermesBin, hh, "set", "memory.provider", "memport"); err != nil {
			fmt.Printf("couldn't set Hermes's memory provider (%v)\nnext: hermes config set memory.provider memport   (then restart Hermes)\n", err)
			return
		}
		if prev != "" {
			fmt.Printf("Hermes's memory provider set to memport (was %s); restart Hermes\n", prev)
		} else {
			fmt.Println("Hermes's memory provider set to memport; restart Hermes")
		}

	default:
		fail(fmt.Errorf("unknown agent %q (supported: claude-code, hermes; anything else: see `memport hook capture/recall`)", args[1]))
	}
}

// ---- memport scrub -------------------------------------------------

func cmdScrub(args []string) {
	fs := flag.NewFlagSet("scrub", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	dryRun := fs.Bool("dry-run", false, "only report what would change")
	wikiFlag := fs.Bool("wiki", false, "also rewrite an external wiki (MEMPORT_WIKI_PATH)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	parseFlags(fs, args)
	mem := mustOpen(*rootArg)
	defer mem.Close()
	rep, err := mem.Scrub(memory.ScrubOptions{DryRun: *dryRun, IncludeExternalWiki: *wikiFlag})
	if err != nil {
		fail(err)
	}
	if *asJSON {
		printJSON(rep)
		return
	}
	if len(rep.Findings) == 0 {
		fmt.Println("no secrets found in stored memory.")
		return
	}
	verb := "scrubbed"
	if rep.DryRun {
		verb = "would scrub"
	}
	fmt.Printf("%s %d item(s):\n", verb, len(rep.Findings))
	for _, f := range rep.Findings {
		fmt.Printf("  %-6s %-28s %s\n         %s\n", f.Tier, f.Ref, strings.Join(f.Kinds, ","), f.Preview)
	}
	for _, s := range rep.Skipped {
		fmt.Println("  skipped: " + s)
	}
	if rep.DryRun {
		fmt.Println("\nnothing changed (dry run). run without --dry-run to apply; originals are backed up first.")
	} else if rep.Backup != "" {
		fmt.Printf("\noriginals saved to %s\nthat copy still contains the secrets: delete it once this looks right.\n", rep.Backup)
	}
}

// cmdReembed recomputes vectors stored under another embedding model
// (say, saved with Ollama, now running on the fallback, or the reverse).
func cmdReembed(args []string) {
	fs := flag.NewFlagSet("reembed", flag.ExitOnError)
	rootArg := fs.String("root", defaultRoot(), "memory root dir")
	parseFlags(fs, args)
	mem := mustOpen(*rootArg)
	defer mem.Close()
	before, err := mem.Vector.StaleModelCount()
	if err != nil {
		fail(err)
	}
	if before == 0 {
		fmt.Printf("nothing to do: every memory already uses %s\n", mem.Embedder.Name())
		return
	}
	n, err := mem.Reembed()
	if err != nil {
		fail(fmt.Errorf("re-embedded %d of %d, then: %w (run again to continue)", n, before, err))
	}
	fmt.Printf("re-embedded %d memories with %s\n", n, mem.Embedder.Name())
}

// hermesHome is where Hermes keeps its config and plugins: $HERMES_HOME,
// or ~/.hermes.
func hermesHome(home string) string {
	if h := os.Getenv("HERMES_HOME"); h != "" {
		return h
	}
	return filepath.Join(home, ".hermes")
}

// hermesConfigErr runs `hermes config <args>` against the Hermes home hh
// and returns its trimmed output. It gives up after a minute: the first
// run in a new home can install Hermes's dependencies.
func hermesConfigErr(bin, hh string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"config"}, args...)...)
	cmd.Env = append(os.Environ(), "HERMES_HOME="+hh)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("hermes config %s timed out", args[0])
	}
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

func hermesConfig(bin, hh string, args ...string) string {
	v, _ := hermesConfigErr(bin, hh, args...)
	return v
}
