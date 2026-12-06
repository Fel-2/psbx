// Package assets holds the files baked into the binary so that an install is a
// single executable: guest entrypoint, image recipes, shipped kits and the
// default config.
package assets

import (
	"embed"
	"io/fs"
)

//go:embed files
var embedded embed.FS

// FS is the embedded tree rooted at "files".
var FS, _ = fs.Sub(embedded, "files")
