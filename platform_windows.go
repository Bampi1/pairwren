package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"github.com/ncruces/zenity"
	"golang.org/x/sys/windows"
)

// prepare stops console windows from flashing up behind the app.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// killTree ends the agent and everything it started.
func killTree(cmd *exec.Cmd) error {
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	prepare(kill)
	if kill.Run() != nil {
		return cmd.Process.Kill()
	}
	return nil
}

func shellOpen(file, args string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	f, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	a, err := windows.UTF16PtrFromString(args)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, f, a, nil, windows.SW_SHOWNORMAL)
}

func openTerminal(command string) error {
	return shellOpen("powershell.exe", `-NoExit -ExecutionPolicy Bypass -Command "`+command+`"`)
}

func openBrowser(url string) { shellOpen(url, "") }

func pickFolder(current string) (string, error) {
	opts := []zenity.Option{zenity.Directory(), zenity.Title("Choose a project folder")}
	if current != "" {
		opts = append(opts, zenity.Filename(current+`\`))
	}
	dir, err := zenity.SelectFile(opts...)
	if errors.Is(err, zenity.ErrCanceled) {
		return "", nil
	}
	return dir, err
}

// openWindow shows the app and blocks until it is closed. It returns false if
// the WebView2 runtime (part of Windows 11 and most Windows 10 PCs) is missing.
func openWindow(url string) bool {
	if v, err := webviewloader.GetInstalledVersion(); err != nil || v == "" {
		return false
	}
	runtime.LockOSThread() // a window belongs to the thread that made it
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus:     true,
		DataPath:      filepath.Join(os.Getenv("LOCALAPPDATA"), "Tandem"),
		WindowOptions: webview2.WindowOptions{Title: "Tandem", Width: 1180, Height: 800, IconId: 1, Center: true},
	})
	if w == nil {
		return false
	}
	defer w.Destroy()
	w.SetSize(760, 520, webview2.HintMin)
	w.Navigate(url)
	w.Run()
	return true
}
