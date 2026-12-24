package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBringOver(t *testing.T) {
	cfg, cache, dir := t.TempDir(), t.TempDir(), t.TempDir()
	old := filepath.Join(cfg, oldName, "settings.json")
	os.MkdirAll(filepath.Dir(old), 0o700)
	os.WriteFile(old, []byte(`{"mode":"discuss","lead":"codex","rounds":4}`), 0o600)

	// A build made under the old name.
	e := newEngine(func(_ context.Context, x Turn, _ Sink) (Result, error) {
		if x.Write {
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("built"), 0o644)
		}
		return Result{Text: "VERDICT: APPROVED"}, nil
	})
	e.undo = &undoStore{filepath.Join(cache, oldName, "undo")}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("before"), 0o644)
	s := defaultSettings()
	s.Dir = dir
	runToEnd(t, e, s)

	bringOver(cfg, cache)
	srv := newServer(e, filepath.Join(cfg, "Pairwren", "settings.json"))
	if srv.settings.Mode != "discuss" || srv.settings.Rounds != 4 {
		t.Errorf("%+v", srv.settings)
	}
	e.undo = &undoStore{filepath.Join(cache, "Pairwren", "undo")}
	pl, err := e.UndoPlan(context.Background(), dir)
	if err != nil || len(pl.Changes) != 1 {
		t.Fatalf("%+v %v", pl, err)
	}
	if err := e.Undo(dir, pl.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "before" {
		t.Errorf("%q", b)
	}

	// A second start replaces nothing.
	srv.save(s)
	bringOver(cfg, cache)
	if got := newServer(e, srv.cfgPath).settings; got.Mode != "build" {
		t.Error("the old settings came back")
	}
	bringOver(t.TempDir(), t.TempDir()) // a new user has nothing to bring
}
