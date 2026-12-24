package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// oldName is what the app was called up to version 0.2.1.
const oldName = "Tandem"

// bringOver takes the settings and the undo copies along from the old name. It
// never replaces anything, so it does its work once.
func bringOver(cfg, cache string) {
	to := filepath.Join(cfg, "Pairwren", "settings.json")
	if missing(to) {
		if raw, err := os.ReadFile(filepath.Join(cfg, oldName, "settings.json")); err == nil {
			os.MkdirAll(filepath.Dir(to), 0o700)
			os.WriteFile(to, raw, 0o600)
		}
	}
	// Moved, not copied, because this can be large.
	from := filepath.Join(cache, oldName, "undo")
	to = filepath.Join(cache, "Pairwren", "undo")
	if missing(to) && !missing(from) {
		os.MkdirAll(filepath.Dir(to), 0o700)
		os.Rename(from, to)
	}
}

func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}
