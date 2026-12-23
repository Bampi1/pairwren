package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func ps(c string) string {
	out, _ := exec.Command("powershell.exe", "-NoProfile", "-Command", c).CombinedOutput()
	return strings.TrimSpace(string(out))
}

const look = `Get-Process claude,codex -EA SilentlyContinue | % { $p=$_; "$($p.Name) $($p.Id) title=[$($p.MainWindowTitle)]"; netstat -ano | Select-String "LISTENING\s+$($p.Id)$" | % { $_.Line } }`

func TestDiagLogin(t *testing.T) {
	for _, agent := range []string{Claude, Codex} {
		path, err := findAgent(agent)
		if err != nil {
			t.Fatal(err)
		}
		for name, open := range map[string]func() error{
			"direct":     func() error { return shellOpen(path, loginArgs(agent)) },
			"powershell": func() error { return shellOpen("powershell.exe", `-NoExit -Command "& '`+path+`' `+loginArgs(agent)+`"`) },
		} {
			t.Logf("== %s %s: %v", agent, name, open())
			for range 3 {
				time.Sleep(8 * time.Second)
				t.Logf("%s", ps(look))
			}
			ps("Stop-Process -Name claude,codex,powershell_x -Force -EA SilentlyContinue")
			time.Sleep(time.Second)
		}
	}
}
