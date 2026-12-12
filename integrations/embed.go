// Package integrations embeds agent plugins that `memport hooks
// install` writes into place, so a single binary carries them.
package integrations

import "embed"

// Hermes is the Hermes memory-provider plugin (hermes/memport/...).
//
//go:embed hermes/memport/plugin.yaml hermes/memport/__init__.py hermes/memport/README.md
var Hermes embed.FS
