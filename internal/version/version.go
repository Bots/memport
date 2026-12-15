// Package version says which memport build is running.
package version

import "runtime/debug"

// Version is stamped by deploy/release.sh:
//
//	-ldflags "-X github.com/Bots/memport/internal/version.Version=v0.1.3"
var Version = ""

// String is the stamped version, else the module version `go install
// ...@v0.1.3` records, else "dev" for a local build.
func String() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
