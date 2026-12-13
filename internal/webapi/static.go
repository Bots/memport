// Static frontend assets for memport-web, embedded into the binary
// so it stays a single static build artifact like the rest of the
// toolchain -- no separate asset directory to ship, no npm build.
//
// Layout:
//
//	/          static/index.html  project landing page
//	/app       static/app.html    the app (hash-routed: /app#/recall)
//	/<asset>   static/<asset>     css, js, fonts, favicon
//
// Any other unknown path falls back to the app shell, so old
// bookmarks like /recall still land somewhere useful.
package webapi

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var staticFiles embed.FS

const appShell = "app.html"

// StaticHandler serves the embedded landing page, app shell and
// assets.
func StaticHandler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err) // embed is compiled in; a missing "static" dir is a build bug, not a runtime condition
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			fileServer.ServeHTTP(w, r)
			return
		case "/app", "/app/":
			http.ServeFileFS(w, r, sub, appShell)
			return
		}
		if _, err := fs.Stat(sub, httpPathToFSPath(r.URL.Path)); err != nil {
			http.ServeFileFS(w, r, sub, appShell)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

// serveStaticFile serves one named embedded file (e.g. login.html).
func serveStaticFile(w http.ResponseWriter, r *http.Request, name string) {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	http.ServeFileFS(w, r, sub, name)
}

func httpPathToFSPath(p string) string {
	p = p[1:] // fs.Sub paths are relative, no leading slash
	if p == "" {
		return "."
	}
	return p
}
