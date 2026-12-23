// Package store opens the files of the network boot image: the regular files
// directly in one directory, which deploy.sh swaps as a whole.
package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Dir is the image's directory. It may be a symlink that changes at any time,
// or not exist yet.
type Dir string

// Open returns a file of the image. name may start with a slash, as firmware
// and HTTP clients send it, but can't name anything outside the directory.
func (d Dir) Open(name string) (*os.File, fs.FileInfo, error) {
	name = strings.TrimPrefix(name, "/")
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\\x00") {
		return nil, nil, fs.ErrNotExist
	}
	path := filepath.Join(string(d), name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fs.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	if info, err = f.Stat(); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}
