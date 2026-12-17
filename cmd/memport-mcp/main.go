// memport-mcp: exposes PortableMemory as native MCP tools for any
// MCP-compatible agent. Point every agent you use at the same --root
// (or $MEMPORT_HOME) directory, or the same memport-web server with
// --remote, and they all share one memory, regardless of which model
// is behind them.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/version"
)

var mem backend

type rememberInput struct {
	Text   string `json:"text" jsonschema:"the thing to remember, in plain language"`
	Source string `json:"source,omitempty" jsonschema:"a short label for where this came from"`
}

type recallInput struct {
	Query string `json:"query" jsonschema:"what you want to recall"`
	TopK  int    `json:"top_k,omitempty" jsonschema:"max matches per tier, default 5"`
}

type statsInput struct{}

type forgetInput struct {
	IDs []int64 `json:"ids" jsonschema:"the memory numbers to delete, as memport_recall shows them (#12 is 12)"`
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// jsonResult shows v as indented JSON, which agents read reliably
// (Go's %+v struct dump isn't meant for them).
func jsonResult(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return textResult(fmt.Sprint(v))
	}
	return textResult(string(b))
}

type forgetResult struct {
	Forgotten []int64 `json:"forgotten"`
	NotFound  []int64 `json:"not_found,omitempty"`
}

func toolForget(ctx context.Context, req *mcp.CallToolRequest, in forgetInput) (*mcp.CallToolResult, any, error) {
	if len(in.IDs) == 0 {
		return nil, nil, fmt.Errorf("give the ids of the memories to forget (from memport_recall)")
	}
	res := forgetResult{Forgotten: []int64{}}
	for _, id := range in.IDs {
		ok, err := mem.Forget(id, "mcp")
		if err != nil {
			return nil, nil, err
		}
		if ok {
			res.Forgotten = append(res.Forgotten, id)
		} else {
			res.NotFound = append(res.NotFound, id)
		}
	}
	return jsonResult(res), res, nil
}

// pausedMsg answers a save while the user has paused capture. Worded
// so the agent neither retries nor works around it.
const pausedMsg = "Not stored: the user has paused memport's automatic capture. Don't retry or try to save this another way; carry on without saving."

func toolRemember(ctx context.Context, req *mcp.CallToolRequest, in rememberInput) (*mcp.CallToolResult, any, error) {
	source := in.Source
	if source == "" {
		source = "agent"
	}
	if mem.CapturePaused() {
		return textResult(pausedMsg), memory.RememberResult{Stored: false, Reason: "capture paused"}, nil
	}
	result, err := mem.Remember(in.Text, source)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(result), result, nil
}

func toolRecall(ctx context.Context, req *mcp.CallToolRequest, in recallInput) (*mcp.CallToolResult, any, error) {
	topK := in.TopK
	if topK <= 0 {
		topK = 5
	}
	result, err := mem.Recall(in.Query, topK)
	if err != nil {
		return nil, nil, err
	}
	text := result.AsText()
	return textResult(text), map[string]string{"result": text}, nil
}

func toolStats(ctx context.Context, req *mcp.CallToolRequest, in statsInput) (*mcp.CallToolResult, any, error) {
	stats, err := mem.Stats()
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(stats), stats, nil
}

func main() {
	root := flag.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	remote := flag.String("remote", os.Getenv("MEMPORT_REMOTE"), "memport-web server URL instead of a local root (env MEMPORT_REMOTE)")
	tokenFile := flag.String("token-file", os.Getenv("MEMPORT_TOKEN_FILE"), "file holding the API token for --remote (env MEMPORT_TOKEN_FILE)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("memport-mcp " + version.String())
		return
	}

	if *remote != "" {
		if *root != "" {
			log.Fatalf("memport-mcp: --root and --remote don't mix: pick a local root or a server")
		}
		rm, err := hooks.LoadRemote(*remote, *tokenFile)
		if err != nil {
			log.Fatalf("memport-mcp: %v", err)
		}
		if hooks.TokenFileTooOpen(*tokenFile) {
			log.Printf("memport-mcp: warning: %s can be read by other users on this machine (chmod 600 it)", *tokenFile)
		}
		rm.SetWiki(os.Getenv("MEMPORT_WIKI_PATH")) // this machine's notes, next to the server's memories
		mem = remoteBackend{rm}
	} else {
		r := *root
		if r == "" {
			r = os.Getenv("MEMPORT_HOME")
		}
		if r == "" {
			r = "~/.memport"
		}
		local, err := memory.Open(r, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
		if err != nil {
			log.Fatalf("memport-mcp: open memory at %s: %v", r, err)
		}
		mem = localBackend{local}
	}
	defer mem.Close()

	server := mcp.NewServer(&mcp.Implementation{Name: "memport", Version: version.String()}, &mcp.ServerOptions{
		Instructions: "Portable, local-first memory for LLMs. Call memport_remember after " +
			"learning anything worth keeping about the user or their projects. Call " +
			"memport_recall before answering anything that might depend on prior context. " +
			"The memory is shared across every agent pointed at the same root or server, " +
			"so it survives switching models. Don't save passwords, API keys or tokens " +
			"(memport scrubs them anyway). Call memport_forget only when the user asks you to " +
			"forget or delete something, with the ids memport_recall showed.",
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_remember",
		Description: "Store something worth remembering, as searchable memory. Secrets are scrubbed before storing.",
	}, toolRemember)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_recall",
		Description: "Look up prior memory relevant to a query: stored memories and the user's wiki pages.",
	}, toolRecall)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_forget",
		Description: "Forget memories by id (the #numbers memport_recall shows). They go to the trash, restorable for 7 days on the web app's Trash page. Only when the user asks to forget something.",
	}, toolForget)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_stats",
		Description: "Report how much is stored, and where the files live on disk.",
	}, toolStats)

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatalf("memport-mcp: %v", err)
	}
}
