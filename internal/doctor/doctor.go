// Package doctor checks how this machine's agents are wired to memport:
// which store each one uses, whether those stores answer, and whether
// anything is stale. Built after a day of silent mismatches (two
// stores nobody knew were separate, a Hermes plugin two versions old,
// an MCP entry pointing at a week-old binary), each of which a one-shot
// check would have caught.
package doctor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Level is how bad a finding is.
type Level int

const (
	OK Level = iota
	Warn
	Fail
)

func (l Level) String() string {
	return [...]string{"ok", "warn", "FAIL"}[l]
}

// Finding is one line of the report.
type Finding struct {
	Level Level
	Area  string
	Msg   string
}

// Consumer is one place an agent reaches memport.
type Consumer struct {
	Name      string
	Binary    string // what it runs
	Remote    string // server URL, or "" for a local root
	TokenFile string
	Root      string // local root when Remote is "" ("" = default)
	// Capture is true for hooks and the Hermes plugin, which only need
	// a capture token; the MCP server needs a full one.
	Capture bool
}

// Target is where a consumer's memory lives, as a comparable string.
func (c Consumer) Target() string {
	if c.Remote != "" {
		return c.Remote
	}
	if c.Root != "" {
		return "local " + c.Root
	}
	return "local default root"
}

// Env is what Run reads. The defaults read the real machine; tests
// swap in fakes.
type Env struct {
	Home        string
	HermesHome  string
	Self        string // this binary's version
	EnvRemote   string // $MEMPORT_REMOTE in this shell
	Version     func(binary string) (string, error)
	CheckRemote func(url, tokenFile string) RemoteStatus
	CheckLocal  func(root string) LocalStatus
	HermesFiles fs.FS // the plugin files this build would install
}

// RemoteStatus is what a server said, asked with a token.
type RemoteStatus struct {
	Err       error  // unreachable or token refused
	Scope     string // "full" or "capture"
	Embedder  string
	Stale     int
	Paused    bool
	Memories  int
	TokenMode os.FileMode
	Queued    int // captures waiting on this machine to be sent
}

// LocalStatus is what a local root holds.
type LocalStatus struct {
	Err      error
	Embedder string
	Note     string
	Memories int
	Stale    int
}

// Run builds the report.
func Run(e Env) []Finding {
	var out []Finding
	add := func(l Level, area, f string, a ...any) { out = append(out, Finding{l, area, fmt.Sprintf(f, a...)}) }

	var consumers []Consumer
	cs, fs := claudeHooks(filepath.Join(e.Home, ".claude", "settings.json"))
	consumers, out = append(consumers, cs...), append(out, fs...)
	if c, ok := claudeMCP(filepath.Join(e.Home, ".claude.json")); ok {
		consumers = append(consumers, c)
	}
	hc, hf := hermes(e)
	consumers, out = append(consumers, hc...), append(out, hf...)
	if len(consumers) == 0 {
		add(Warn, "agents", "no agent is wired to memport (memport hooks install claude-code, or add memport-mcp to an agent)")
		return out
	}

	// binaries: each consumer should run this build
	seen := map[string]bool{}
	for _, c := range consumers {
		if c.Binary == "" || seen[c.Binary] {
			continue
		}
		seen[c.Binary] = true
		v, err := e.Version(c.Binary)
		switch {
		case err != nil:
			add(Fail, c.Name, "can't run %s: %v", c.Binary, err)
		case v != e.Self:
			add(Warn, c.Name, "%s is %s, this memport is %s (rebuild or reinstall it)", c.Binary, v, e.Self)
		default:
			add(OK, c.Name, "%s is current (%s)", c.Binary, v)
		}
	}

	// one store: every consumer should agree
	targets := map[string][]string{}
	for _, c := range consumers {
		targets[c.Target()] = append(targets[c.Target()], c.Name)
	}
	if len(targets) > 1 {
		var parts []string
		for t, names := range targets {
			parts = append(parts, fmt.Sprintf("%s -> %s", strings.Join(names, ", "), t))
		}
		sort.Strings(parts)
		add(Fail, "one store", "agents use different stores, so what one saves the others never see:\n  %s", strings.Join(parts, "\n  "))
	} else {
		for t := range targets {
			add(OK, "one store", "every agent uses %s", t)
		}
	}

	// the stores themselves
	checked := map[string]RemoteStatus{}
	for _, c := range consumers {
		if c.Remote == "" {
			continue
		}
		key := c.Remote + "\x00" + c.TokenFile
		st, done := checked[key]
		if !done {
			st = e.CheckRemote(c.Remote, c.TokenFile)
			checked[key] = st
			if st.Err != nil {
				add(Fail, c.Remote, "%v", st.Err)
			} else {
				tok := ""
				if c.TokenFile != "" {
					tok = " with " + filepath.Base(c.TokenFile)
				}
				if st.Scope == "capture" {
					add(OK, c.Remote, "answers%s (a capture token: it can capture and recall, not read stats)", tok)
				} else {
					add(OK, c.Remote, "answers%s; %d memories, embedder %s", tok, st.Memories, st.Embedder)
				}
				if strings.HasPrefix(st.Embedder, "hash") {
					add(Warn, c.Remote, "keyword-only search (no Ollama on the server)")
				}
				if st.Stale > 0 {
					add(Warn, c.Remote, "%d memories saved with another embedding model; re-embed on the Dashboard", st.Stale)
				}
				if st.Paused {
					add(Warn, c.Remote, "capture is paused: agents save nothing")
				}
			}
			if st.Queued > 0 {
				add(Warn, c.Remote, "%d captures queued on this machine while the server was unreachable; they go with the next capture", st.Queued)
			}
			if st.TokenMode&0o077 != 0 {
				add(Fail, c.TokenFile, "others on this machine can read the token (chmod 600 %s)", c.TokenFile)
			}
		}
		if st.Err != nil {
			continue
		}
		switch {
		case !c.Capture && st.Scope == "capture":
			add(Fail, c.Name, "uses a capture token, which can't save or search; it needs a full token")
		case c.Capture && st.Scope == "full":
			add(Warn, c.Name, "uses a full token (%s); hooks only need a capture token, which can't read or delete your memory if it leaks", c.TokenFile)
		}
	}
	localDone := map[string]bool{}
	for _, c := range consumers {
		if c.Remote != "" || localDone[c.Root] {
			continue
		}
		localDone[c.Root] = true
		st := e.CheckLocal(c.Root)
		name := c.Target()
		if st.Err != nil {
			add(Fail, name, "%v", st.Err)
			continue
		}
		add(OK, name, "%d memories, embedder %s", st.Memories, st.Embedder)
		if st.Note != "" {
			add(Warn, name, "%s", st.Note)
		}
		if st.Stale > 0 {
			add(Warn, name, "%d memories saved with another embedding model; run memport reembed", st.Stale)
		}
	}
	if e.EnvRemote != "" && len(targets) == 1 {
		for t := range targets {
			if t != e.EnvRemote {
				add(Warn, "shell", "MEMPORT_REMOTE here is %s, but agents use %s", e.EnvRemote, t)
			}
		}
	}
	return out
}

// ---- Claude Code ----------------------------------------------------

const hookMarker = " hook claude-code "

func claudeHooks(path string) ([]Consumer, []Finding) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var s struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, []Finding{{Fail, "Claude Code hooks", fmt.Sprintf("%s isn't valid JSON: %v", path, err)}}
	}
	var cmds []string
	events := map[string]bool{}
	for ev, groups := range s.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if strings.Contains(h.Command, hookMarker) {
					cmds = append(cmds, h.Command)
					events[ev] = true
				}
			}
		}
	}
	if len(cmds) == 0 {
		return nil, nil
	}
	var out []Finding
	for _, ev := range []string{"UserPromptSubmit", "Stop", "PreCompact"} {
		if !events[ev] {
			out = append(out, Finding{Warn, "Claude Code hooks", "no " + ev + " hook (memport hooks install claude-code)"})
		}
	}
	// the three should agree; report the first and flag any that differ
	first := consumerFromArgs("Claude Code hooks", splitShell(cmds[0]))
	first.Capture = true
	for _, c := range cmds[1:] {
		o := consumerFromArgs("", splitShell(c))
		if o.Target() != first.Target() || o.Binary != first.Binary {
			out = append(out, Finding{Fail, "Claude Code hooks", "the hooks disagree about binary or store; reinstall them"})
			break
		}
	}
	return []Consumer{first}, out
}

func claudeMCP(path string) (Consumer, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Consumer{}, false
	}
	var s struct {
		MCP map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(data, &s) != nil {
		return Consumer{}, false
	}
	m, ok := s.MCP["memport"]
	if !ok {
		return Consumer{}, false
	}
	c := consumerFromArgs("Claude Code MCP", append([]string{m.Command}, m.Args...))
	applyEnv(&c, m.Env)
	return c, true
}

// ---- Hermes ---------------------------------------------------------

func hermes(e Env) ([]Consumer, []Finding) {
	hh := e.HermesHome
	if _, err := os.Stat(hh); err != nil {
		return nil, nil
	}
	var cs []Consumer
	var out []Finding
	env := readDotEnv(filepath.Join(hh, ".env"))
	cfg, _ := os.ReadFile(filepath.Join(hh, "config.yaml"))

	if provider := yamlValue(cfg, "memory", "provider"); provider == "memport" {
		c := Consumer{Name: "Hermes plugin", Binary: env["MEMPORT_BIN"], Capture: true}
		if c.Binary == "" {
			c.Binary, _ = exec.LookPath("memport")
		}
		applyEnv(&c, env)
		cs = append(cs, c)
		out = append(out, comparePlugin(filepath.Join(hh, "plugins", "memport"), e.HermesFiles)...)
	}
	if cmd, args, ok := yamlMCP(cfg, "memport"); ok {
		bin := cmd
		if !filepath.IsAbs(bin) {
			out = append(out, Finding{Warn, "Hermes MCP", fmt.Sprintf("command %q is a relative path; it depends on where Hermes starts", cmd)})
		}
		// only the flags count: whether Hermes hands its .env to MCP
		// servers isn't something to bet on, so wire the server explicitly
		cs = append(cs, consumerFromArgs("Hermes MCP", append([]string{bin}, args...)))
	}
	return cs, out
}

// comparePlugin checks the installed Hermes plugin is the one this
// build carries: an old plugin may call memport in ways that ignore
// MEMPORT_REMOTE.
func comparePlugin(dir string, want fs.FS) []Finding {
	if want == nil {
		return nil
	}
	var stale []string
	_ = fs.WalkDir(want, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		w, _ := fs.ReadFile(want, p)
		got, err := os.ReadFile(filepath.Join(dir, filepath.Base(p)))
		if err != nil || !bytes.Equal(got, w) {
			stale = append(stale, filepath.Base(p))
		}
		return nil
	})
	if len(stale) > 0 {
		return []Finding{{Fail, "Hermes plugin", fmt.Sprintf("out of date (%s differ from this build); run memport hooks install hermes and restart Hermes", strings.Join(stale, ", "))}}
	}
	return []Finding{{OK, "Hermes plugin", "matches this build"}}
}

// ---- parsing helpers ------------------------------------------------

func consumerFromArgs(name string, args []string) Consumer {
	c := Consumer{Name: name}
	if len(args) == 0 {
		return c
	}
	c.Binary = expandHome(args[0])
	var norm []string // --k=v becomes --k v
	for _, a := range args[1:] {
		if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "-") {
			norm = append(norm, k, v)
		} else {
			norm = append(norm, a)
		}
	}
	for i := 0; i < len(norm); i++ {
		next := ""
		if i+1 < len(norm) {
			next = norm[i+1]
		}
		switch strings.TrimLeft(norm[i], "-") {
		case "remote":
			c.Remote, i = strings.TrimRight(next, "/"), i+1
		case "token-file":
			c.TokenFile, i = expandHome(next), i+1
		case "root":
			c.Root, i = expandHome(next), i+1
		}
	}
	return c
}

func applyEnv(c *Consumer, env map[string]string) {
	if c.Remote == "" && env["MEMPORT_REMOTE"] != "" {
		c.Remote = strings.TrimRight(env["MEMPORT_REMOTE"], "/")
		c.TokenFile = expandHome(env["MEMPORT_TOKEN_FILE"])
	}
	if c.Remote == "" && c.Root == "" && env["MEMPORT_HOME"] != "" {
		c.Root = expandHome(env["MEMPORT_HOME"])
	}
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// splitShell splits a POSIX command line as ShellQuote writes it:
// words, single quotes, and '\” inside them.
func splitShell(s string) []string {
	var out []string
	var cur strings.Builder
	inWord, inQuote := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inQuote && ch == '\'':
			inQuote = false
		case inQuote:
			cur.WriteByte(ch)
		case ch == '\'':
			inQuote, inWord = true, true
		case ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case ch == ' ' || ch == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(ch)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

func readDotEnv(path string) map[string]string {
	env := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return env
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, "MEMPORT_") {
			continue // only memport's own keys: the rest may be secrets
		}
		env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return env
}

// yamlValue reads parent.key from a simple block-style YAML file. Enough
// for Hermes's config; not a YAML parser.
func yamlValue(data []byte, parent, key string) string {
	in := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		t := strings.TrimSpace(line)
		if indent == 0 {
			in = strings.TrimSuffix(t, ":") == parent && strings.HasSuffix(t, ":")
			continue
		}
		if in && indent > 0 {
			if k, v, ok := strings.Cut(t, ":"); ok && k == key {
				return strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	return ""
}

// yamlMCP finds mcp_servers.<name> in Hermes's config: its command and
// args (a "- item" list or a [a, b] flow list).
func yamlMCP(data []byte, name string) (cmd string, args []string, ok bool) {
	lines := strings.Split(string(data), "\n")
	inServers, inEntry, inArgs := false, false, false
	entryIndent := -1
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			inServers = t == "mcp_servers:"
			inEntry, inArgs = false, false
			continue
		}
		if !inServers {
			continue
		}
		if !inEntry || indent <= entryIndent {
			inEntry = t == name+":"
			inArgs = false
			if inEntry {
				entryIndent, ok = indent, true
			}
			continue
		}
		if inArgs && strings.HasPrefix(t, "- ") {
			args = append(args, strings.Trim(strings.TrimSpace(t[2:]), `"'`))
			continue
		}
		inArgs = false
		k, v, _ := strings.Cut(t, ":")
		v = strings.TrimSpace(v)
		switch k {
		case "command":
			cmd = strings.Trim(v, `"'`)
		case "args":
			if strings.HasPrefix(v, "[") {
				for _, a := range strings.Split(strings.Trim(v, "[]"), ",") {
					if a = strings.Trim(strings.TrimSpace(a), `"'`); a != "" {
						args = append(args, a)
					}
				}
			} else {
				inArgs = true
			}
		}
	}
	return cmd, args, ok
}

// RunVersion runs `binary --version` and returns its last word.
func RunVersion(binary string) (string, error) {
	if _, err := os.Stat(binary); err != nil {
		if p, lerr := exec.LookPath(binary); lerr == nil {
			binary = p
		} else {
			return "", err
		}
	}
	cmd := exec.Command(binary, "--version")
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.Output(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("%s --version didn't answer", binary)
	}
	if err != nil {
		return "", fmt.Errorf("%s --version: %v (too old to have --version?)", binary, err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("%s --version printed nothing", binary)
	}
	return f[len(f)-1], nil
}
