package main

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

// A PC can be without Edge and Chrome, but it has WebView2, or Pairwren would
// have no window. WebView2 only works inside another program, so Pairwren starts
// itself once more to be that program. Nothing of it shows on the screen.

// takePicture opens the page, waits a moment and writes a picture of it. If the
// page hangs, this does too, until Pairwren ends it.
func takePicture(page, out, profile string, flags []string) int {
	runtime.LockOSThread() // WebView2 answers through the messages of this thread
	windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
	user32 := windows.NewLazySystemDLL("user32.dll")
	setTimer, getMessage, dispatch := user32.NewProc("SetTimer"), user32.NewProc("GetMessageW"), user32.NewProc("DispatchMessageW")

	var view unsafe.Pointer // an ICoreWebView2
	loads := 0
	loaded := func(uintptr, unsafe.Pointer) {
		switch loads++; loads {
		case 1: // the empty page
			devTools(view, "Emulation.setDeviceMetricsOverride", `{"width":1280,"height":800,"deviceScaleFactor":1,"mobile":false}`, func(uintptr, unsafe.Pointer) {
				call(view, navigate, text(page))
			})
		case 2:
			setTimer.Call(0, 0, 3000, 0) // some errors take a moment, and so do some pages
		}
	}
	for i, f := range flags {
		if strings.Contains(f, " ") {
			flags[i] = `"` + f + `"`
		}
	}
	options := &viewOptions{&viewOptionsMethods, strings.Join(flags, " ")}
	kept = append(kept, options)
	made, err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(nil, windows.StringToUTF16Ptr(profile), uintptr(unsafe.Pointer(options)),
		then(func(_ uintptr, environment unsafe.Pointer) {
			if environment == nil {
				os.Exit(3)
			}
			const nowhere = ^uintptr(2) // HWND_MESSAGE, the parent of windows that are never shown
			call(environment, addRef)
			call(environment, createController, nowhere, then(func(_ uintptr, controller unsafe.Pointer) {
				if controller == nil {
					os.Exit(4)
				}
				call(controller, addRef)
				call(controller, putBounds, uintptr(unsafe.Pointer(&windows.Rect{Right: 1280, Bottom: 800})))
				call(controller, putIsVisible, 1) // or the page would not draw anything
				call(controller, getView, uintptr(unsafe.Pointer(&view)))
				call(view, addNavigationCompleted, then(loaded), uintptr(unsafe.Pointer(new(int64))))
				call(view, addPermissionRequested, then(func(_ uintptr, request unsafe.Pointer) {
					call(request, putState, 2) // no, because the question would show on the screen
				}), uintptr(unsafe.Pointer(new(int64))))
				call(view, addProcessFailed, then(func(_ uintptr, failure unsafe.Pointer) {
					var kind int32
					if call(failure, getKind, uintptr(unsafe.Pointer(&kind))); kind < 2 { // it is gone, and not only slow
						os.Exit(8)
					}
				}), uintptr(unsafe.Pointer(new(int64))))
				call(view, navigate, text("about:blank"))
			}))
		}))
	if err != nil || made != 0 {
		return 5
	}
	var msg struct {
		window         uintptr
		kind           uint32
		wParam, lParam uintptr
		time           uint32
		x, y           int32
		_              uint32
	}
	const wmTimer = 0x113
	for asked := false; ; {
		if more, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(more) <= 0 {
			return 6
		}
		if msg.window == 0 && msg.kind == wmTimer && !asked {
			asked = true
			devTools(view, "Page.captureScreenshot", `{"format":"png"}`, func(_ uintptr, answer unsafe.Pointer) {
				var picture struct{ Data []byte }
				if json.Unmarshal([]byte(windows.UTF16PtrToString((*uint16)(answer))), &picture) != nil || len(picture.Data) == 0 || os.WriteFile(out, picture.Data, 0o600) != nil {
					os.Exit(7)
				}
				os.Exit(0)
			})
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

// Where these methods are in the lists of the objects that WebView2 gives out.
const (
	addRef = 1 // of each object

	createController = 3 // of an ICoreWebView2Environment

	putIsVisible = 4 // of an ICoreWebView2Controller
	putBounds    = 6
	getView      = 25

	navigate               = 5 // of an ICoreWebView2
	addNavigationCompleted = 15
	addPermissionRequested = 23
	addProcessFailed       = 25
	callDevToolsMethod     = 36

	putState = 7 // of an ICoreWebView2PermissionRequestedEventArgs
	getKind  = 3 // of an ICoreWebView2ProcessFailedEventArgs
)

// call calls a method of an object.
//
//go:uintptrescapes
func call(object unsafe.Pointer, method uintptr, args ...uintptr) uintptr {
	methods := *(*unsafe.Pointer)(object)
	r, _, _ := syscall.SyscallN(*(*uintptr)(unsafe.Add(methods, method*unsafe.Sizeof(method))), append([]uintptr{uintptr(object)}, args...)...)
	return r
}

func devTools(view unsafe.Pointer, method, params string, answer func(uintptr, unsafe.Pointer)) {
	call(view, callDevToolsMethod, text(method), text(params), then(answer))
}

// kept is what WebView2 may still use, which Go cannot know.
var kept []any

func text(s string) uintptr {
	p := windows.StringToUTF16Ptr(s)
	kept = append(kept, p)
	return uintptr(unsafe.Pointer(p))
}

// handler is an object that WebView2 calls back.
type handler struct {
	methods *[4]uintptr
	invoke  func(uintptr, unsafe.Pointer)
}

func then(f func(uintptr, unsafe.Pointer)) uintptr {
	h := &handler{&handlerMethods, f}
	kept = append(kept, h)
	return uintptr(unsafe.Pointer(h))
}

// viewOptions is an ICoreWebView2EnvironmentOptions.
type viewOptions struct {
	methods *[11]uintptr
	flags   string
}

const noInterface = 0x80004002

var (
	anyObject   = windows.GUID{Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}} // IUnknown
	optionsID   = windows.GUID{Data1: 0x2FDE08A8, Data2: 0x1E9A, Data3: 0x4766, Data4: [8]byte{0x8C, 0x05, 0x95, 0xA9, 0xCE, 0xB9, 0xD1, 0xC5}}
	copyText    = windows.NewLazySystemDLL("shlwapi.dll").NewProc("SHStrDupW")
	counted     = windows.NewCallback(func(unsafe.Pointer) uintptr { return 1 }) // for AddRef and Release
	ignore      = windows.NewCallback(func(unsafe.Pointer, uintptr) uintptr { return 0 })
	giveNothing = windows.NewCallback(func(_ unsafe.Pointer, out *uintptr) uintptr { *out = 0; return 0 })
	giveNo      = windows.NewCallback(func(_ unsafe.Pointer, out *int32) uintptr { *out = 0; return 0 })
	giveFlags   = windows.NewCallback(func(o *viewOptions, out *uintptr) uintptr { return giveText(o.flags, out) })
	giveVersion = windows.NewCallback(func(_ unsafe.Pointer, out *uintptr) uintptr { return giveText("89.0.774.44", out) }) // the oldest one that will do
	findOptions = windows.NewCallback(func(o unsafe.Pointer, id *windows.GUID, out *unsafe.Pointer) uintptr {
		return find(o, id, out, optionsID)
	})
	findHandler = windows.NewCallback(func(h unsafe.Pointer, id *windows.GUID, out *unsafe.Pointer) uintptr {
		return find(h, id, out, anyObject)
	})
	callHandler = windows.NewCallback(func(h *handler, a uintptr, b unsafe.Pointer) uintptr { h.invoke(a, b); return 0 })

	handlerMethods     = [4]uintptr{findHandler, counted, counted, callHandler}
	viewOptionsMethods = [11]uintptr{findOptions, counted, counted, giveFlags, ignore, giveNothing, ignore, giveVersion, ignore, giveNo, ignore}
)

func find(object unsafe.Pointer, id *windows.GUID, out *unsafe.Pointer, is windows.GUID) uintptr {
	if *id != anyObject && *id != is {
		*out = nil
		return noInterface
	}
	*out = object
	return 0
}

func giveText(s string, out *uintptr) uintptr {
	r, _, _ := copyText.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(s))), uintptr(unsafe.Pointer(out)))
	return r
}
