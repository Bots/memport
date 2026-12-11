// memport-web: a local web UI over the same PortableMemory used by
// the CLI, TUI, and MCP server. Binds to 127.0.0.1 by default --
// this is a local tool, not a hosted service, and is not meant to
// be exposed on a network without the operator deliberately adding
// their own auth/reverse proxy in front of it.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/webapi"
)

func main() {
	root := flag.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	addr := flag.String("addr", "127.0.0.1:7417", "address to listen on")
	flag.Parse()

	r := *root
	if r == "" {
		r = os.Getenv("MEMPORT_HOME")
	}
	if r == "" {
		r = "~/.memport"
	}

	mem, err := memory.Open(r, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
	if err != nil {
		log.Fatalf("memport-web: open memory at %s: %v", r, err)
	}
	defer mem.Close()

	mux := webapi.NewMux(mem)
	log.Printf("memport-web: serving %s on http://%s", mem.Root, *addr)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatalf("memport-web: %v", err)
	}
}
