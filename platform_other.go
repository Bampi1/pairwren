//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
)

// Pairwren ships for Windows. On other systems it runs in the browser, which is
// enough for development and tests.

func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

func shellOpen(string, string) error {
	return errors.New("Pairwren can open a terminal on Windows only. No terminal was opened.")
}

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
