package oauth

import (
	"embed"
	"io/fs"
)

//go:embed static/*
var webFS embed.FS

var webHttpFs fs.FS = func() fs.FS {
	sub, err := fs.Sub(webFS, "static")
	if err != nil {
		panic(err)
	}
	return sub
}()
