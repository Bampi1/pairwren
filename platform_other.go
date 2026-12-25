//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// Pairwren ships for Windows. On other systems it runs in the browser, which is
// enough for development and tests.

func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

func shellOpen(string, string) error {
	return errors.New("Pairwren can open this on Windows only. Nothing was opened.")
}

// browsers lists the programs that can take a picture of a page.
func browsers() (found []string) {
	for _, name := range []string{os.Getenv("PAIRWREN_CHROMIUM"), "chromium", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			found = append(found, p)
		}
	}
	return found
}

// takePicture is for a PC without such a program. See camera_windows.go.
func takePicture(page, out, profile string, flags []string) int { return 1 }

func pickFolder(string) (string, error) {
	return "", errors.New("The folder picker works on Windows only. Type the folder's path instead.")
}

func flashWindow() {}

func openWindow(string) bool { return false }

func openBrowser(url string) {
	fmt.Println("Open", url)
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	exec.Command(name, url).Start()
}
