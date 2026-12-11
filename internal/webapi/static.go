// Static frontend assets for memport-web, embedded into the binary
// so it stays a single static build artifact like the rest of the
// toolchain -- no separate asset directory to ship, no npm build.
package webapi

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var staticFiles embed.FS

// StaticHandler serves the embedded frontend. Falls back to
// index.html for any unknown path so client-side routing (the plain
// JS router in app.js) works on a hard refresh of e.g. /wiki.
func StaticHandler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err) // embed is compiled in; a missing "static" dir is a build bug, not a runtime condition
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fs.Stat(sub, httpPathToFSPath(r.URL.Path)); err != nil {
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})
}

func httpPathToFSPath(p string) string {
	p = p[1:] // fs.Sub paths are relative, no leading slash
	if p == "" {
		return "."
	}
	return p
}
