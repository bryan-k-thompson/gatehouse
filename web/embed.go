// Package web holds the page people see, embedded in the binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed app
var files embed.FS

// FS is the page's files, with index.html at its root.
var FS = func() fs.FS {
	sub, err := fs.Sub(files, "app")
	if err != nil {
		panic(err)
	}
	return sub
}()
