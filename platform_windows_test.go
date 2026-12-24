package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These change the machine, so they run only in the build workflow.
func realInstall(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_INSTALL") == "" {
		t.Skip("set PAIRWREN_REAL_INSTALL to run")
	}
}

func TestShellOpen(t *testing.T) {
	realInstall(t)
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran.txt")
	script := filepath.Join(dir, "mark.cmd")
	os.WriteFile(script, []byte("@echo %1> \""+mark+"\"\r\n"), 0o600)
	if err := shellOpen(script, "login"); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		if _, err := os.Stat(mark); err == nil {
			time.Sleep(500 * time.Millisecond) // let it close before cleanup
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("the program never ran")
}

// Fails when OpenAI changes the line we replace, so we can drop or update the fix.
func TestCodexInstallerStillNeedsFix(t *testing.T) {
	realInstall(t)
	resp, err := http.Get("https://chatgpt.com/codex/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	script, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(script), codexArchLine); n != 1 {
		t.Errorf("found the line %d times, want 1", n)
	}
}

func TestRealInstall(t *testing.T) {
	realInstall(t)
	for _, agent := range []string{Claude, Codex} {
		cmd := exec.Command("powershell.exe", "-NoProfile", "-Command", installCommand(agent))
		// The workflow runs in PowerShell 7, whose module path breaks Windows
		// PowerShell. A window the user opens does not have it.
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "PSMODULEPATH=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		out, err := cmd.CombinedOutput()
		t.Logf("%s\n%s", agent, out)
		if err != nil {
			t.Errorf("%s: %v", agent, err)
		}
		path, err := findAgent(agent)
		t.Logf("found %q %v", path, err)
	}
	// This process still has the PATH from before the install, like an open app.
	for _, s := range agentStatuses(context.Background()) {
		if s.State != "signedOut" {
			t.Errorf("%s is %s, want signedOut", s.Agent, s.State)
		}
	}
}
