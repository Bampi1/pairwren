package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"github.com/ncruces/zenity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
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
		DataPath:      filepath.Join(os.Getenv("LOCALAPPDATA"), "Pairwren"),
		WindowOptions: webview2.WindowOptions{Title: "Pairwren", Width: 1180, Height: 800, IconId: 1, Center: true},
	})
	if w == nil {
		return false
	}
	defer w.Destroy()
	hwnd := uintptr(w.Window())
	window.Store(hwnd)
	defer window.Store(0)
	if systemIsDark() {
		on := int32(1)
		windows.DwmSetWindowAttribute(windows.HWND(hwnd), windows.DWMWA_USE_IMMERSIVE_DARK_MODE, unsafe.Pointer(&on), 4)
	}
	w.SetSize(760, 520, webview2.HintMin)
	w.Navigate(url)
	w.Run()
	return true
}

var (
	window        atomic.Uintptr // the app's window, or 0 when it runs in a browser
	flashWindowEx = windows.NewLazySystemDLL("user32.dll").NewProc("FlashWindowEx")
)

// flashWindow lights up the taskbar button until the user opens the window.
func flashWindow() {
	hwnd := window.Load()
	if hwnd == 0 {
		return
	}
	const trayUntilForeground = 0x2 | 0xC // FLASHW_TRAY | FLASHW_TIMERNOFG
	info := struct {
		size    uint32
		hwnd    uintptr
		flags   uint32
		count   uint32
		timeout uint32
	}{hwnd: hwnd, flags: trayUntilForeground}
	info.size = uint32(unsafe.Sizeof(info))
	flashWindowEx.Call(uintptr(unsafe.Pointer(&info)))
}

// systemIsDark makes the title bar match the page, which follows Windows' own
// light or dark setting.
func systemIsDark() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	light, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && light == 0
}
