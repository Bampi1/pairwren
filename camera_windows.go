package main

import (
	"encoding/json"
	"os"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// takePicture is what Pairwren does when it is started to take a picture of a
// page. A PC can be without Edge and Chrome, but it has WebView2, or Pairwren
// would have no window. WebView2 only works inside another program, and this is
// that program. Nothing of it shows on the screen.
func takePicture(page, out, profile string) int {
	user32 := windows.NewLazySystemDLL("user32.dll")
	setTimer, getMessage, dispatch := user32.NewProc("SetTimer"), user32.NewProc("GetMessageW"), user32.NewProc("DispatchMessageW")

	w := edge.NewChromium()
	w.DataPath = profile
	w.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
	var view *edge.ICoreWebView2
	loaded := false
	w.NavigationCompletedCallback = func(v *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		if view == nil { // the empty page
			view = v
			devTools(view, "Emulation.setDeviceMetricsOverride", `{"width":1280,"height":800,"deviceScaleFactor":1,"mobile":false}`, func(string) { w.Navigate(page) })
		} else if !loaded {
			loaded = true
			setTimer.Call(0, 0, 3000, 0) // some errors take a moment, and so do some pages
		}
	}
	const nowhere = ^uintptr(2) // HWND_MESSAGE, the parent of windows that are never shown
	if !w.Embed(nowhere) {
		return 1
	}
	if c := w.GetController(); c != nil {
		if box, err := c.GetBounds(); err == nil {
			box.Right, box.Bottom = 1280, 800
			c.PutBounds(*box)
		}
	}
	w.Show()
	w.Navigate("about:blank")
	var msg struct {
		window         uintptr
		kind           uint32
		wParam, lParam uintptr
		time           uint32
		x, y           int32
		_              uint32
	}
	const wmTimer = 0x113
	asked := false
	for {
		if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			return 1
		}
		if msg.window == 0 && msg.kind == wmTimer && !asked {
			asked = true
			devTools(view, "Page.captureScreenshot", `{"format":"png"}`, func(answer string) {
				var picture struct{ Data []byte }
				if json.Unmarshal([]byte(answer), &picture) != nil || len(picture.Data) == 0 || os.WriteFile(out, picture.Data, 0o600) != nil {
					os.Exit(2)
				}
				os.Exit(0)
			})
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

// toolsAnswer gets the answer of the browser's developer tools. The browser
// sees it as an ICoreWebView2CallDevToolsProtocolMethodCompletedHandler.
type toolsAnswer struct {
	methods *[4]uintptr
	then    func(answer string)
}

var (
	toolsAnswers []*toolsAnswer // so that Go keeps what only the browser still points to
	toolsMethods = [4]uintptr{
		windows.NewCallback(func(this *toolsAnswer, _ uintptr, out **toolsAnswer) uintptr { *out = this; return 0 }), // QueryInterface
		windows.NewCallback(func(*toolsAnswer) uintptr { return 1 }),                                                 // AddRef
		windows.NewCallback(func(*toolsAnswer) uintptr { return 1 }),                                                 // Release
		windows.NewCallback(func(this *toolsAnswer, _ uintptr, answer *uint16) uintptr { // Invoke
			this.then(windows.UTF16PtrToString(answer))
			return 0
		}),
	}
)

func devTools(view *edge.ICoreWebView2, method, params string, then func(answer string)) {
	a := &toolsAnswer{&toolsMethods, then}
	toolsAnswers = append(toolsAnswers, a)
	m, _ := windows.UTF16PtrFromString(method)
	p, _ := windows.UTF16PtrFromString(params)
	const callDevToolsProtocolMethod = 36 // its place in the list of the view's methods
	methods := *(**[callDevToolsProtocolMethod + 1]uintptr)(unsafe.Pointer(view))
	syscall.SyscallN(methods[callDevToolsProtocolMethod], uintptr(unsafe.Pointer(view)), uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(a)))
}
