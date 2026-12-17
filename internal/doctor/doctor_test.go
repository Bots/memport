package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fakeEnv(home string) Env {
	return Env{
		Home: home, HermesHome: filepath.Join(home, ".hermes"), Self: "v2",
		Version: func(b string) (string, error) {
			if strings.Contains(b, "old") {
				return "v1", nil
			}
			return "v2", nil
		},
		CheckRemote: func(url, tf string) RemoteStatus {
			return RemoteStatus{Scope: "full", Embedder: "hash-bow-fallback", Memories: 3}
		},
		CheckLocal:  func(root string) LocalStatus { return LocalStatus{Embedder: "ollama:nomic-embed-text", Memories: 214} },
		HermesFiles: fstest.MapFS{"__init__.py": {Data: []byte("new plugin")}},
	}
}

func has(fs []Finding, l Level, area, sub string) bool {
	for _, f := range fs {
		if f.Level == l && f.Area == area && strings.Contains(f.Msg, sub) {
			return true
		}
	}
	return false
}

// The setup from 2026-12-16: hooks on the laptop store, a fact saved on
// the server, a stale Hermes plugin, Hermes's MCP on an old relative
// binary. Every one of those must show up.
func TestDoctorCatchesTheSplitSetup(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude", "settings.json"), `{"hooks":{
		"UserPromptSubmit":[{"hooks":[{"command":"/bin/memport hook claude-code prompt"}]}],
		"Stop":[{"hooks":[{"command":"/bin/memport hook claude-code stop"}]}],
		"PreCompact":[{"hooks":[{"command":"/bin/memport hook claude-code pre-compact"}]}]}}`)
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"memport":{"command":"/bin/memport-mcp","args":["--remote","https://m.example/","--token-file","/t"]}}}`)
	write(t, filepath.Join(home, ".hermes", "config.yaml"), "memory:\n  provider: memport\nmcp_servers:\n  other:\n    command: x\n  memport:\n    command: ../memport/bin/old-memport-mcp\n    enabled: true\n")
	write(t, filepath.Join(home, ".hermes", "plugins", "memport", "__init__.py"), "old plugin")

	got := Run(fakeEnv(home))
	for _, want := range []struct {
		l          Level
		area, text string
	}{
		{Fail, "one store", "different stores"},
		{Fail, "Hermes plugin", "out of date"},
		{Warn, "Hermes MCP", "relative path"},
		{Warn, "Hermes MCP", "is v1"},
		{Warn, "https://m.example", "keyword-only"},
	} {
		if !has(got, want.l, want.area, want.text) {
			t.Errorf("missing %s %s %q in:\n%v", want.l, want.area, want.text, got)
		}
	}
}

func TestDoctorHappyPathAndTokenScopes(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude", "settings.json"), `{"hooks":{
		"UserPromptSubmit":[{"hooks":[{"command":"/bin/memport hook claude-code prompt --remote https://m.example --token-file '/home/x/my token'"}]}],
		"Stop":[{"hooks":[{"command":"/bin/memport hook claude-code stop --remote https://m.example --token-file '/home/x/my token'"}]}],
		"PreCompact":[{"hooks":[{"command":"/bin/memport hook claude-code pre-compact --remote https://m.example --token-file '/home/x/my token'"}]}]}}`)
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"memport":{"command":"/bin/memport-mcp","args":["--remote=https://m.example","--token-file","/home/x/full"]}}}`)
	e := fakeEnv(home)
	e.CheckRemote = func(url, tf string) RemoteStatus {
		if tf == "/home/x/my token" {
			return RemoteStatus{Scope: "capture"}
		}
		return RemoteStatus{Scope: "full", Embedder: "ollama:nomic-embed-text"}
	}
	got := Run(e)
	if !has(got, OK, "one store", "https://m.example") {
		t.Errorf("want one store: %v", got)
	}
	if !has(got, OK, "https://m.example", "with my token (a capture token") || !has(got, OK, "https://m.example", "with full; 0 memories") {
		t.Errorf("want one line per token, capture without a count: %v", got)
	}
	for _, f := range got {
		if f.Level != OK {
			t.Errorf("unexpected %v", f)
		}
	}

	// MCP with a capture token can't work
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"memport":{"command":"/bin/memport-mcp","args":["--remote","https://m.example","--token-file","/home/x/my token"]}}}`)
	if got := Run(e); !has(got, Fail, "Claude Code MCP", "capture token") {
		t.Errorf("want capture-token failure for MCP: %v", got)
	}
}

func TestYamlMCPFlowAndBlockArgs(t *testing.T) {
	cfg := []byte("mcp_servers:\n  memport:\n    command: /x/memport-mcp\n    args: [--remote, \"https://a\"]\n  next:\n    command: y\n")
	cmd, args, ok := yamlMCP(cfg, "memport")
	if !ok || cmd != "/x/memport-mcp" || strings.Join(args, " ") != "--remote https://a" {
		t.Fatalf("%q %q %v", cmd, args, ok)
	}
	cfg = []byte("mcp_servers:\n  memport:\n    command: /x/m\n    args:\n      - --root\n      - /r\n    enabled: true\n")
	if _, args, _ := yamlMCP(cfg, "memport"); strings.Join(args, " ") != "--root /r" {
		t.Fatalf("%q", args)
	}
}
