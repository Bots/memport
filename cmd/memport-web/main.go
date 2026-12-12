// memport-web: a local web UI over the same PortableMemory used by
// the CLI, TUI, and MCP server. Binds to 127.0.0.1 by default --
// this is a local tool first. To run it on a server, put it behind a
// TLS reverse proxy and turn on the built-in password login
// (MEMPORT_WEB_PASSWORD_HASH); see docs/deploy.md. It refuses to
// listen on a non-loopback address without that login.
//
// Usage:
//
//	memport-web [--root DIR] [--addr HOST:PORT] [--trust-proxy] [--secure-cookies]
//	memport-web hash-password        # reads a password on stdin, prints the hash
package main

import (
	"bufio"
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/webapi"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		hashPassword()
		return
	}

	root := flag.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	addr := flag.String("addr", "127.0.0.1:7417", "address to listen on")
	trustProxy := flag.Bool("trust-proxy", false, "behind a TLS reverse proxy: trust X-Forwarded-For for login throttling and mark the session cookie Secure")
	secureCookies := flag.Bool("secure-cookies", false, "mark the session cookie Secure (implied by --trust-proxy)")
	insecureNoAuth := flag.Bool("insecure-no-auth", false, "allow a non-loopback --addr without a login (do not use on a public network)")
	flag.Parse()

	r := *root
	if r == "" {
		r = os.Getenv("MEMPORT_HOME")
	}
	if r == "" {
		r = "~/.memport"
	}

	auth, err := authFromEnv(*trustProxy, *secureCookies)
	if err != nil {
		log.Fatalf("memport-web: %v", err)
	}
	if auth == nil && !isLoopback(*addr) && !*insecureNoAuth {
		log.Fatalf("memport-web: refusing to serve your memory on %s without a login. "+
			"Set MEMPORT_WEB_PASSWORD_HASH (see: memport-web hash-password), or bind to 127.0.0.1.", *addr)
	}

	mem, err := memory.Open(r, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
	if err != nil {
		log.Fatalf("memport-web: open memory at %s: %v", r, err)
	}
	defer mem.Close()

	handler, err := webapi.NewHandler(mem, auth)
	if err != nil {
		log.Fatalf("memport-web: %v", err)
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	mode := "no login (local only)"
	if auth != nil {
		mode = "password login"
	}
	log.Printf("memport-web: serving %s on http://%s (%s)", mem.Root, *addr, mode)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("memport-web: %v", err)
	}
}

// authFromEnv turns on the login when MEMPORT_WEB_PASSWORD_HASH is
// set. MEMPORT_WEB_SESSION_KEY (base64, >= 32 bytes) keeps sessions
// valid across restarts; without it every restart logs you out.
func authFromEnv(trustProxy, secureCookies bool) (*webapi.Auth, error) {
	hash := strings.TrimSpace(os.Getenv("MEMPORT_WEB_PASSWORD_HASH"))
	if hash == "" {
		return nil, nil
	}
	if err := webapi.ValidatePasswordHash(hash); err != nil {
		return nil, fmt.Errorf("MEMPORT_WEB_PASSWORD_HASH: %w", err)
	}
	a := &webapi.Auth{
		PasswordHash:  hash,
		SecureCookies: secureCookies || trustProxy,
		TrustProxy:    trustProxy,
	}
	if raw := strings.TrimSpace(os.Getenv("MEMPORT_WEB_SESSION_KEY")); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(key) < 32 {
			return nil, fmt.Errorf("MEMPORT_WEB_SESSION_KEY must be base64 of at least 32 bytes (e.g. openssl rand -base64 32)")
		}
		a.SessionKey = key
	}
	return a, nil
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hashPassword() {
	fmt.Fprintln(os.Stderr, "password (min 12 chars), then Enter:")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		log.Fatalf("memport-web: read password: %v", err)
	}
	h, err := webapi.HashPassword(strings.TrimRight(line, "\r\n"))
	if err != nil {
		log.Fatalf("memport-web: %v", err)
	}
	fmt.Println(h)
}
