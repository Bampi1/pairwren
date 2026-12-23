//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
)

// Tandem ships for Windows. On other systems it runs in the browser, which is
// enough for development and tests.

func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

func openTerminal(string) error {
	return errors.New("Installing and signing in from the app works on Windows only. Use your terminal instead.")
}

func pickFolder(string) (string, error) {
	return "", errors.New("The folder picker works on Windows only. Type the folder's path instead.")
}

func openWindow(string) bool { return false }

func openBrowser(url string) {
	fmt.Println("Open", url)
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	exec.Command(name, url).Start()
}
