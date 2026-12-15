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
//
// Hosted (multi-tenant) mode: accounts, a waitlist, one memory per
// account under DATA/tenants/<id>/:
//
//	memport-web --hosted --data DIR --base-url https://memport.example.com [--quota-mb 200]
//	memport-web admin add-user --data DIR --base-url URL --email E [--admin] [--import-root DIR]
//	memport-web admin reset-link --data DIR --base-url URL --email E
//	memport-web admin users --data DIR
package main

import (
	"bufio"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Bots/memport/internal/accounts"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/tenants"
	"github.com/Bots/memport/internal/version"
	"github.com/Bots/memport/internal/webapi"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println("memport-web " + version.String())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		hashPassword()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		adminCmd(os.Args[2:])
		return
	}

	root := flag.String("root", "", "memory root dir (default: $MEMPORT_HOME or ~/.memport)")
	addr := flag.String("addr", "127.0.0.1:7417", "address to listen on")
	trustProxy := flag.Bool("trust-proxy", false, "behind a TLS reverse proxy: trust X-Forwarded-For for login throttling and mark the session cookie Secure")
	secureCookies := flag.Bool("secure-cookies", false, "mark the session cookie Secure (implied by --trust-proxy)")
	insecureNoAuth := flag.Bool("insecure-no-auth", false, "allow a non-loopback --addr without a login (do not use on a public network)")
	hosted := flag.Bool("hosted", false, "multi-tenant mode: accounts, waitlist, one memory per account (needs --data and --base-url)")
	dataDir := flag.String("data", "", "hosted mode: directory for accounts.db and tenants/")
	baseURL := flag.String("base-url", "", "hosted mode: public URL, used in invite links")
	quotaMB := flag.Int64("quota-mb", 200, "hosted mode: storage per account in MB (0 = unlimited)")
	flag.Parse()

	if *hosted {
		serveHosted(*addr, *dataDir, *baseURL, *quotaMB, *trustProxy, *secureCookies)
		return
	}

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
	ln := listen(*addr)
	log.Printf("memport-web: serving %s on http://%s (%s)", mem.Root, *addr, mode)
	if err := srv.Serve(ln); err != nil {
		log.Fatalf("memport-web: %v", err)
	}
}

// listen binds addr before anything says "serving", and explains the
// usual failure: another memport-web (or something else) has the port.
func listen(addr string) net.Listener {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln
	}
	// EADDRINUSE on Unix; Windows says "Only one usage of each socket address"
	if errors.Is(err, syscall.EADDRINUSE) || strings.Contains(err.Error(), "Only one usage of each socket address") {
		log.Fatalf("memport-web: %s is already in use. If memport-web is already running, open http://%s; "+
			"otherwise pick another address, e.g. --addr 127.0.0.1:7418", addr, addr)
	}
	log.Fatalf("memport-web: %v", err)
	return nil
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

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func openHostedStores(dataDir string) (*accounts.Store, *tenants.Pool) {
	if dataDir == "" {
		log.Fatal("memport-web: --data is required in hosted mode")
	}
	acc, err := accounts.Open(filepath.Join(dataDir, "accounts.db"))
	if err != nil {
		log.Fatalf("memport-web: accounts: %v", err)
	}
	pool, err := tenants.NewPool(filepath.Join(dataDir, "tenants"), 32, nil)
	if err != nil {
		log.Fatalf("memport-web: tenants: %v", err)
	}
	return acc, pool
}

func serveHosted(addr, dataDir, baseURL string, quotaMB int64, trustProxy, secureCookies bool) {
	acc, pool := openHostedStores(dataDir)
	defer acc.Close()
	defer pool.Close()
	h, err := webapi.NewHosted(&webapi.Hosted{
		Accounts:      acc,
		Pool:          pool,
		QuotaBytes:    quotaMB << 20,
		BaseURL:       baseURL,
		SecureCookies: secureCookies || trustProxy,
		TrustProxy:    trustProxy,
		Google:        googleFromEnv(),
		// MEMPORT_SIGNUPS=open shows the "request access" form again
		OpenSignups: strings.EqualFold(strings.TrimSpace(os.Getenv("MEMPORT_SIGNUPS")), "open"),
	})
	if err != nil {
		log.Fatalf("memport-web: %v", err)
	}
	go func() {
		for range time.Tick(time.Hour) {
			_ = acc.PruneSessions()
		}
	}()
	// no memory contents, emails or tokens are ever logged
	ln := listen(addr)
	log.Printf("memport-web: hosted mode on http://%s for %s (quota %d MB per account)", addr, baseURL, quotaMB)
	if err := newServer(addr, h).Serve(ln); err != nil {
		log.Fatalf("memport-web: %v", err)
	}
}

// adminCmd manages accounts from the server's shell. Links it prints
// are one-time and expire in 7 days; send them yourself.
func adminCmd(args []string) {
	if len(args) < 1 {
		log.Fatal("usage: memport-web admin add-user|reset-link|users|backup --data DIR ...")
	}
	if args[0] == "backup" {
		backupCmd(args[1:])
		return
	}
	if args[0] == "backup-latest" {
		// stdout is the tar: used by an off-server machine whose SSH key
		// may run only this (deploy/backup-pull.sh)
		fs := flag.NewFlagSet("admin backup-latest", flag.ExitOnError)
		out := fs.String("out", "", "snapshot folder given to admin backup --out")
		_ = fs.Parse(args[1:])
		dir, err := tenants.Latest(*out)
		if err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		if err := tenants.WriteTar(os.Stdout, dir); err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		return
	}
	fs := flag.NewFlagSet("admin "+args[0], flag.ExitOnError)
	dataDir := fs.String("data", "", "hosted data directory")
	baseURL := fs.String("base-url", "", "public URL for links")
	email := fs.String("email", "", "account email")
	admin := fs.Bool("admin", false, "make the account an admin")
	importRoot := fs.String("import-root", "", "copy an existing memport root (facts.db, vectors.db, wiki/) into the new account")
	_ = fs.Parse(args[1:])
	acc, pool := openHostedStores(*dataDir)
	defer acc.Close()
	defer pool.Close()
	link := func(token string) string { return strings.TrimRight(*baseURL, "/") + "/welcome#" + token }
	needURL := func() {
		if !strings.HasPrefix(*baseURL, "http") {
			log.Fatal("memport-web: --base-url is required, e.g. https://memport.example.com")
		}
	}

	switch args[0] {
	case "add-user":
		needURL()
		u, err := acc.CreateUser(*email, *admin, "")
		if err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		if *importRoot != "" {
			if err := pool.ImportRoot(*importRoot, u.TenantID); err != nil {
				_ = acc.DeleteUser(u.ID)
				log.Fatalf("memport-web: import (account not created): %v", err)
			}
			fmt.Printf("copied %s into the new account (the original is untouched)\n", *importRoot)
		}
		token, err := acc.NewLink("set-password", u.Email, 7*24*time.Hour)
		if err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		fmt.Printf("created %s%s\nset-password link (one use, 7 days):\n%s\n", u.Email, map[bool]string{true: " (admin)"}[u.IsAdmin], link(token))
	case "reset-link":
		needURL()
		token, err := acc.NewLink("reset", *email, 7*24*time.Hour)
		if err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		fmt.Printf("reset link for %s (one use, 7 days; logs out all sessions once used):\n%s\n", *email, link(token))
	case "users":
		users, err := acc.Users()
		if err != nil {
			log.Fatalf("memport-web: %v", err)
		}
		for _, u := range users {
			used, _ := pool.Usage(u.TenantID)
			fmt.Printf("%-4d %-32s admin=%-5v password=%-5v %6.1f MB  since %s\n", u.ID, u.Email, u.IsAdmin, u.HasPassword, float64(used)/(1<<20), u.Created.Format("2006-01-02"))
		}
	default:
		log.Fatalf("memport-web: unknown admin command %q", args[0])
	}
}

// backupCmd snapshots a hosted data directory while the server runs,
// then keeps only the newest --keep snapshots. Getting them off the
// machine (encrypted) is a separate step: see docs/hosted.md.
func backupCmd(args []string) {
	fs := flag.NewFlagSet("admin backup", flag.ExitOnError)
	dataDir := fs.String("data", "", "hosted data directory")
	out := fs.String("out", "", "folder to put snapshots in (not inside --data)")
	keep := fs.Int("keep", 7, "how many snapshots to keep in --out")
	_ = fs.Parse(args)
	if *dataDir == "" || *out == "" {
		log.Fatal("usage: memport-web admin backup --data DIR --out DIR [--keep 7]")
	}
	d, _ := filepath.Abs(*dataDir)
	o, _ := filepath.Abs(*out)
	if o == d || strings.HasPrefix(o, d+string(filepath.Separator)) {
		log.Fatal("memport-web: --out must be outside --data, or snapshots would be backed up into each other")
	}
	if _, err := os.Stat(filepath.Join(d, "accounts.db")); err != nil {
		log.Fatalf("memport-web: %s has no accounts.db; is it a hosted data directory?", d)
	}
	rep, err := tenants.Snapshot(d, o, time.Now())
	if err != nil {
		log.Fatalf("memport-web: backup: %v", err)
	}
	fmt.Printf("snapshot %s: accounts + %d memory folders, %.1f MB\n", rep.Dir, rep.Tenants, float64(rep.Bytes)/(1<<20))
	removed, err := tenants.Prune(o, *keep)
	if err != nil {
		log.Fatalf("memport-web: prune: %v", err)
	}
	for _, r := range removed {
		fmt.Printf("removed old snapshot %s\n", r)
	}
}

// googleFromEnv turns on "Continue with Google" when both
// MEMPORT_GOOGLE_CLIENT_ID and MEMPORT_GOOGLE_CLIENT_SECRET are set
// (the secret belongs in the env file, never on the command line).
func googleFromEnv() *webapi.Google {
	id := strings.TrimSpace(os.Getenv("MEMPORT_GOOGLE_CLIENT_ID"))
	secret := strings.TrimSpace(os.Getenv("MEMPORT_GOOGLE_CLIENT_SECRET"))
	switch {
	case id == "" && secret == "":
		return nil
	case id == "" || secret == "":
		log.Fatal("memport-web: set both MEMPORT_GOOGLE_CLIENT_ID and MEMPORT_GOOGLE_CLIENT_SECRET, or neither")
	}
	log.Printf("memport-web: Google sign-in on (client %s...)", id[:min(12, len(id))])
	return &webapi.Google{ClientID: id, ClientSecret: secret}
}
