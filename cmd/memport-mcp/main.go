// memport-mcp: exposes PortableMemory as native MCP tools for any
// MCP-compatible agent. Point every agent you use at the same --root
// (or $MEMPORT_HOME) directory and they all share one memory,
// regardless of which model is behind them.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Bots/memport/internal/memory"
)

var mem *memory.PortableMemory

type rememberInput struct {
	Text   string `json:"text" jsonschema:"the thing to remember, in plain language"`
	Entity string `json:"entity,omitempty" jsonschema:"who/what this is about, defaults to self"`
	Source string `json:"source,omitempty" jsonschema:"a short label for where this came from"`
}

type recallInput struct {
	Query string `json:"query" jsonschema:"what you want to recall"`
	TopK  int    `json:"top_k,omitempty" jsonschema:"max matches per tier, default 5"`
}

type setFactInput struct {
	Entity string `json:"entity" jsonschema:"who/what this fact is about"`
	Key    string `json:"key" jsonschema:"the fact's key"`
	Value  string `json:"value" jsonschema:"the fact's value"`
}

type getFactInput struct {
	Entity string `json:"entity" jsonschema:"who/what this fact is about"`
	Key    string `json:"key" jsonschema:"the fact's key"`
}

type statsInput struct{}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// pausedMsg answers a save while the user has paused capture. Worded
// so the agent neither retries nor works around it.
const pausedMsg = "Not stored: the user has paused memport's automatic capture. Don't retry or try to save this another way; carry on without saving."

func toolRemember(ctx context.Context, req *mcp.CallToolRequest, in rememberInput) (*mcp.CallToolResult, any, error) {
	entity := in.Entity
	if entity == "" {
		entity = "self"
	}
	source := in.Source
	if source == "" {
		source = "agent"
	}
	if mem.CapturePaused() {
		return textResult(pausedMsg), memory.RememberResult{Stored: false, Reason: "capture paused"}, nil
	}
	result, err := mem.Remember(in.Text, entity, source)
	if err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("%+v", result)), result, nil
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

func toolSetFact(ctx context.Context, req *mcp.CallToolRequest, in setFactInput) (*mcp.CallToolResult, any, error) {
	if mem.CapturePaused() {
		return textResult(pausedMsg), map[string]bool{"stored": false}, nil
	}
	if err := mem.SetFact(in.Entity, in.Key, in.Value, "mcp-explicit"); err != nil {
		return nil, nil, err
	}
	msg := fmt.Sprintf("stored: %s.%s = %s", in.Entity, in.Key, in.Value)
	return textResult(msg), map[string]string{"result": msg}, nil
}

func toolGetFact(ctx context.Context, req *mcp.CallToolRequest, in getFactInput) (*mcp.CallToolResult, any, error) {
	fact, err := mem.GetFact(in.Entity, in.Key)
	if err != nil {
		return nil, nil, err
	}
	if fact == nil {
		msg := fmt.Sprintf("no fact found for %s.%s", in.Entity, in.Key)
		return textResult(msg), map[string]string{"result": msg}, nil
	}
	msg := fmt.Sprintf("%s.%s = %s (source: %s, updated: %s)", in.Entity, in.Key, fact.Value, fact.Source, fact.Updated.Format("2006-01-02T15:04:05Z07:00"))
	return textResult(msg), map[string]string{"result": msg}, nil
}

func toolStats(ctx context.Context, req *mcp.CallToolRequest, in statsInput) (*mcp.CallToolResult, any, error) {
	stats, err := mem.Stats()
	if err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("%+v", stats)), stats, nil
}

func main() {
	root := flag.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	flag.Parse()

	r := *root
	if r == "" {
		r = os.Getenv("MEMPORT_HOME")
	}
	if r == "" {
		r = "~/.memport"
	}

	var err error
	mem, err = memory.Open(r, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
	if err != nil {
		log.Fatalf("memport-mcp: open memory at %s: %v", r, err)
	}
	defer mem.Close()

	server := mcp.NewServer(&mcp.Implementation{Name: "memport", Version: "0.1.0"}, &mcp.ServerOptions{
		Instructions: "Portable, local-first memory for LLMs. Call memport_remember after " +
			"learning anything worth keeping about the user or their projects. Call " +
			"memport_recall before answering anything that might depend on prior context. " +
			"The memory is plain local files, shared across every agent pointed at the same " +
			"root, so it survives switching models. Don't save passwords, API keys or tokens " +
			"(memport scrubs them anyway).",
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_remember",
		Description: "Store something worth remembering. The router decides whether it becomes a structured fact, a vector-searchable memory, or both.",
	}, toolRemember)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_recall",
		Description: "Look up prior memory relevant to a query, across structured facts, vector search, and the wiki.",
	}, toolRecall)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_set_fact",
		Description: "Set a structured fact directly, bypassing the router.",
	}, toolSetFact)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_get_fact",
		Description: "Look up one structured fact by exact entity + key.",
	}, toolGetFact)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memport_stats",
		Description: "Report how much is stored in each memory tier, and where the files live on disk.",
	}, toolStats)

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatalf("memport-mcp: %v", err)
	}
}
