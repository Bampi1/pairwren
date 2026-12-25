package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func startPreviews(t *testing.T) *previews {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	p := newPreviews(ln, "http://127.0.0.1:1")
	go http.Serve(ln, p)
	return p
}

// fetch asks the preview's server for exactly this target.
func (p *previews) fetch(t *testing.T, method, host, target string, header ...string) (int, string, http.Header) {
	t.Helper()
	c, err := net.Dial("tcp", "127.0.0.1:"+p.port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ask := method + " " + target + " HTTP/1.1\r\nHost: " + host + "\r\nConnection: close\r\n"
	for i := 0; i < len(header); i += 2 {
		ask += header[i] + ": " + header[i+1] + "\r\n"
	}
	io.WriteString(c, ask+"\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func TestPreviewServer(t *testing.T) {
	p := startPreviews(t)
	dir, outside := t.TempDir(), t.TempDir()
	write(t, outside, map[string]string{"secret.txt": "no"})
	write(t, dir, map[string]string{
		"index.html": "\n<!-- hi -->\n<!DOCTYPE html>\n<p>hi", "plain.htm": "<p>x", "a b/ü#1.js": "ok", "song.mp3": "0123456789", ".env": "no", ".git/config": "no", "sub/.secret": "no",
		"sub/index.html": "<!doctype html>sub", "dist/index.html": "<link href=/assets/a.css>", "dist/assets/a.css": "css", "attachments/x.txt": "text", "SHORT~1.TXT": "no",
	})
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "link.txt"))
	s := p.open(dir)
	if p.open(dir) != s {
		t.Error("the address of a folder changed")
	}
	host := p.host(s)
	for target, want := range map[string]string{
		"/plain.htm":           `<script src="/__pairwren/helper.js"></script><p>x`,
		"/":                    "\n<!-- hi -->\n<!DOCTYPE html>" + `<script src="/__pairwren/helper.js"></script>` + "\n<p>hi",
		"/a%20b/%C3%BC%231.js": "ok", "/sub/": `<!doctype html><script src="/__pairwren/helper.js"></script>sub`, "/attachments/x.txt": "text", "/sub/../plain.htm?x=1": `<script src="/__pairwren/helper.js"></script><p>x`,
		"/.env": "", "/.git/config": "", "/%2egit/config": "", "/sub/.secret": "", "/SUB/.SECRET": "", "/link.txt": "", "/nope": "", "/index.html::$DATA": "", "/x%5c..%5c.env": "", "/SHORT~1.TXT": "",
		"/../" + filepath.Base(outside) + "/secret.txt": "", "/%2e%2e/" + filepath.Base(outside) + "/secret.txt": "", "/a%00b": "",
	} {
		code, body, h := p.fetch(t, "GET", host, target)
		if want == "" && code != 404 || want != "" && (code != 200 || body != want) {
			t.Errorf("%s: %d %q", target, code, body)
		}
		if !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors "+p.app) {
			t.Errorf("%s can be shown anywhere", target)
		}
	}
	if code, _, h := p.fetch(t, "GET", host, "/sub"); code != 302 || h.Get("Location") != "/sub/" && h.Get("Location") != "sub/" {
		t.Error(code, h)
	}
	if code, _, _ := p.fetch(t, "GET", host, "/assets/a.css"); code != 404 {
		t.Error("found it before a page in its folder was opened")
	}
	p.fetch(t, "GET", host, "/dist/index.html")
	if _, body, _ := p.fetch(t, "GET", host, "/assets/a.css"); body != "css" {
		t.Error("a built app does not find its files")
	}
	if code, body, h := p.fetch(t, "GET", host, "/song.mp3", "Range", "bytes=2-4"); code != 206 || body != "234" || h.Get("Content-Type") != "audio/mpeg" {
		t.Error(code, body, h)
	}
	for _, name := range []string{"127.0.0.1:" + p.port, "localhost:" + p.port, "x.localhost:" + p.port, "x" + host, s.name} {
		if code, _, _ := p.fetch(t, "GET", name, "/index.html"); code != 404 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _, _ := p.fetch(t, "POST", host, "/index.html"); code != 405 {
		t.Error("POST", code)
	}
	if code, _, _ := p.fetch(t, "GET", host, "/a%20b/%C3%BC%231.js", "Service-Worker", "script"); code != 405 {
		t.Error("service worker", code)
	}
	if code, _, _ := p.fetch(t, "POST", host, "/__pairwren/report"); code != 405 || len(s.findings()) > 0 {
		t.Error("the user's preview takes reports", code)
	}
	if _, body, _ := p.fetch(t, "GET", host, "/__pairwren/helper.js"); !strings.HasSuffix(body, `({"app":"http://127.0.0.1:1","check":false,"net":false});`+"\n") {
		t.Error(body[max(0, len(body)-90):])
	}
	policy := func() string { _, _, h := p.fetch(t, "GET", host, "/"); return h.Get("Content-Security-Policy") }
	if c := policy(); strings.Contains(c, "https: ") || !strings.Contains(c, "https://unpkg.com") {
		t.Error(c)
	}
	s.net = true
	if c := policy(); !strings.Contains(c, " https: wss:") {
		t.Error(c)
	}
	p.forget(dir)
	if code, _, _ := p.fetch(t, "GET", host, "/"); code != 404 {
		t.Error("still there")
	}
	if utf16 := []byte{0xFF, 0xFE, '<', 0}; !bytes.Equal(withHelper(utf16), utf16) {
		t.Error("broke a UTF-16 page")
	}
}

func TestStamp(t *testing.T) {
	p := startPreviews(t)
	dir := t.TempDir()
	write(t, dir, map[string]string{"index.html": "<p>", "other.txt": "1"})
	s := p.open(dir)
	p.fetch(t, "GET", p.host(s), "/")
	p.fetch(t, "GET", p.host(s), "/later.js")
	last := s.stamp()
	check := func(what string, moved, changed bool) {
		t.Helper()
		now := s.stamp()
		if (now.Now != last.Now) != moved || now.Changed != changed {
			t.Errorf("%s: %+v, then %+v", what, last, now)
		}
		last = now
	}
	check("nothing happened", false, false)
	write(t, dir, map[string]string{"other.txt": "22"})
	check("a file the page does not use", false, false)
	write(t, dir, map[string]string{"later.js": "1"})
	check("a file that was missing", true, true)
	check("it stays so until the page is loaded again", false, true)
	time.Sleep(20 * time.Millisecond)
	write(t, dir, map[string]string{"index.html": "<b>"})
	p.fetch(t, "GET", p.host(s), "/later.js")
	check("the page itself, and half of a new load", true, true)
	p.fetch(t, "GET", p.host(s), "/")
	check("a new load", false, false)
	remove(t, dir, "later.js")
	check("a file is gone", true, true)
	p.fetch(t, "GET", p.host(s), "/later.js")
	check("the page knows", false, false)
}

func TestPagesIn(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"zoo.html": "", "Index.html": "", "about.htm": "", "docs/deep/a.html": "", "docs/b.html": "", "node_modules/x/index.html": "", ".hidden/index.html": "", "app/index.html": `<script type="module" src="/src/main.tsx"></script>`, "x.txt": ""})
	pages, waiting := pagesIn(bg, dir)
	if !slices.Equal(pages, []string{"Index.html", "about.htm", "zoo.html", "docs/b.html", "docs/deep/a.html"}) || waiting {
		t.Error(pages, waiting)
	}
	only := t.TempDir()
	write(t, only, map[string]string{"public/index.html": "<link href=%PUBLIC_URL%/x>"})
	if pages, waiting := pagesIn(bg, only); pages != nil || !waiting {
		t.Error(pages, waiting)
	}
	if pages, _ := pagesIn(bg, filepath.Join(only, "nope")); pages != nil {
		t.Error(pages)
	}
}

func TestPreviewAPI(t *testing.T) {
	e := withStores(t, nil)
	e.previews = startPreviews(t)
	dir := t.TempDir()
	write(t, dir, map[string]string{"index.html": "<p>", "game.html": "<p>"})
	if _, err := e.Preview(bg, "", ""); err == nil {
		t.Error("a preview without a folder")
	}
	if _, err := e.Preview(bg, dir, "A"); err == nil {
		t.Error("a version without a race")
	}
	v, err := e.Preview(bg, dir, "")
	if err != nil || v.Page != "index.html" || v.Net || !slices.Equal(v.Pages, []string{"index.html", "game.html"}) {
		t.Errorf("%+v %v", v, err)
	}
	e.page, e.dir = "game.html", dir
	e.Allow(dir, "", true)
	if v, _ := e.Preview(bg, dir, ""); v.Page != "game.html" || !v.Net {
		t.Errorf("%+v", v)
	}
	if v, _ := e.Preview(bg, t.TempDir(), ""); v.Page != "" || v.Net || v.Pages == nil {
		t.Errorf("%+v", v)
	}
	s := newServer(e, filepath.Join(t.TempDir(), "s.json"))
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if c := w.Header().Get("Content-Security-Policy"); !strings.Contains(c, "frame-src http://*.localhost:"+e.previews.port) || !strings.Contains(c, "script-src 'self';") {
		t.Error(c)
	}
	for _, link := range []string{"file:///C:/Windows/System32/calc.exe", "calc.exe", `C:\x.exe`, "javascript:alert(1)", "ms-settings:x", "//host/share"} {
		if err := s.open("", "", link); err == nil || !strings.Contains(err.Error(), "not a link") {
			t.Errorf("%s: %v", link, err)
		}
	}
	s.settings.Dir = dir
	for _, page := range []string{"../x.html", "nope.html", "x.exe"} {
		if err := s.open(page, "", ""); err == nil || !strings.Contains(err.Error(), "no longer") {
			t.Errorf("%s: %v", page, err)
		}
	}
}

// fakeBrowser takes its picture like a browser that is broken, that never gets
// anywhere, that cannot reach the page, or that is fine.
func fakeBrowser(name string, args []string) int {
	name, page, out := strings.TrimSuffix(name, ".exe"), args[len(args)-1], ""
	for _, a := range args {
		if s, ok := strings.CutPrefix(a, "--screenshot="); ok {
			out = s
		}
	}
	switch name {
	case "broken":
		return 3
	case "hanging":
		time.Sleep(time.Minute)
	case "good":
		u, _ := url.Parse(page)
		r, _ := http.NewRequest("GET", "http://127.0.0.1:"+u.Port()+u.Path, nil)
		r.Host = u.Host
		if resp, err := http.DefaultClient.Do(r); err != nil || resp.StatusCode != 200 {
			return 4
		}
	}
	os.WriteFile(out, []byte("picture by "+name), 0o600)
	return 0
}

func TestNextBrowser(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"index.html": "hi"})
	lower(t, &startTime, 3*time.Second)
	p := startPreviews(t)
	p.browsers = copies(t, "broken", "hanging", "blind", "good")
	names := func() (out string) {
		for _, b := range p.browsers {
			out += strings.TrimSuffix(filepath.Base(b), ".exe") + " "
		}
		return out
	}
	for try := range 2 {
		wasted := p.wasted
		png, found, err := p.photograph(bg, dir, "index.html")
		if string(png) != "picture by good" || found != nil || err != nil {
			t.Fatalf("%q %v %v", png, found, err)
		}
		if try == 1 && p.wasted != wasted {
			t.Error("it tried those that do not work again")
		}
	}
	if names() != "good broken hanging blind " || p.wasted < startTime {
		t.Error(names(), p.wasted)
	}

	// None of them works.
	p.browsers = []string{p.browsers[1], p.browsers[3]}
	png, _, err := p.photograph(bg, dir, "index.html")
	if png != nil || err == nil || err.Error() != "broken did not open the page (exit status 3)\nblind did not open the page" {
		t.Fatalf("%q", err)
	}
	// They do not get to hold up the work for ever.
	lower(t, &patience, 0)
	wasted := p.wasted
	if _, _, again := p.photograph(bg, dir, "index.html"); again == nil || again.Error() != err.Error() || p.wasted != wasted {
		t.Errorf("%q", again)
	}
	p = startPreviews(t)
	p.browsers = []string{}
	if _, _, err := p.photograph(bg, dir, "index.html"); err == nil || err.Error() != "No browser was found that can take one" {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	p.browsers = copies(t, "good")
	if _, _, err := p.photograph(ctx, dir, "index.html"); err == nil || p.wasted != 0 {
		t.Error("stopped, but", err, p.wasted)
	}
}

// Uses the real browsers. Run with PAIRWREN_REAL_PAGE=1.
func TestRealPage(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_PAGE") == "" {
		t.Skip("set PAIRWREN_REAL_PAGE to run")
	}
	for _, browser := range browsers() {
		t.Run(filepath.Base(browser), func(t *testing.T) { realPages(t, browser) })
	}
}

// The preview's own rules keep a page from the network, and so does the browser
// without them.
func TestRealBrowserStaysHome(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_PAGE") == "" {
		t.Skip("set PAIRWREN_REAL_PAGE to run")
	}
	for _, browser := range browsers() {
		t.Run(filepath.Base(browser), func(t *testing.T) {
			var mu sync.Mutex
			hits := map[string]bool{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				hits[r.URL.Path] = true
				if r.URL.Path == "/page" {
					fmt.Fprintf(w, `<script>for(const u of ['/own','http://127.0.0.1:%[1]s/number','http://localhost:%[1]s/local','http://other.localhost:%[1]s/other'])fetch(u,{mode:'no-cors'}).catch(()=>{})</script>`, r.Host[strings.LastIndex(r.Host, ":")+1:])
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(bg, 90*time.Second) // the ways out take their time to fail
			defer cancel()
			tmp := t.TempDir()
			out, profile := filepath.Join(tmp, "page.png"), filepath.Join(tmp, "profile")
			cmd := browserCommand(ctx, browser, "our.localhost", strings.Replace(srv.URL, "127.0.0.1", "our.localhost", 1)+"/page", out, profile)
			prepare(cmd)
			cmd.Cancel = func() error { return killTree(cmd) }
			err := cmd.Run()
			mu.Lock()
			defer mu.Unlock()
			if _, no := os.Stat(out); no != nil || err != nil || !hits["/own"] || hits["/number"] || hits["/local"] || hits["/other"] {
				t.Error(no, err, hits)
			}
			removeSoon(profile)
		})
	}
}

func realPages(t *testing.T, browser string) {
	hits := make(chan string, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits <- r.URL.Path }))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "my page #1 & 50%")
	write(t, dir, map[string]string{
		"in it/ü.html": `<body style="margin:0;background:#ff0000"><img src="` + srv.URL + `/img"><script>
document.body.style.background='#00ff00';fetch('` + srv.URL + `/fetch').catch(()=>{});navigator.sendBeacon('` + srv.URL + `/beacon','x')</script>`,
		"3d.html": `<!doctype html><body style="margin:0"><canvas id=c width=1280 height=800></canvas><script>
const g=c.getContext('webgl');(function f(){g.clearColor(0,0,1,1);g.clear(g.COLOR_BUFFER_BIT);requestAnimationFrame(f)})()</script>`,
		"bad.html": `<!doctype html>
<html><head><link rel=stylesheet href=s.css><script src=gone.js></script></head>
<body class=x><img src=pic.png><img src=optional.png onerror="this.remove()"><script>
document.querySelector('#nope').onclick=1
</script><script>setTimeout(()=>{nothere()},2000);Promise.reject(new TypeError('odd'));new Audio('a.mp3').play();console.error('hm',{a:1})</script></body></html>`,
		"s.css":       ".x{background:url(bg.png)}",
		"talk.html":   `<!doctype html><script>alert(1);const a=confirm('x'),b=prompt('n','z');navigator.serviceWorker?.register('sw.js');document.title=a+b;if(a+b!=='truez')throw a+b</script>`,
		"module.html": `<!doctype html><script type=module>import {x} from './m.js';if(x!==1)throw x</script>`,
		"m.js":        "export const x=1",
		"pushy.html": `<!doctype html><body><script>addEventListener('load',()=>{
const link=o=>{const a=Object.assign(document.createElement('a'),o);document.body.append(a);a.click()},f=document.createElement('iframe');
document.body.append(f);f.contentWindow.print();f.contentWindow.confirm('x');
if(window.open('talk.html'))console.error('opened a window');link({href:'talk.html',target:'_blank'});
link({href:'data:text/plain,x',download:'pairwren-test.txt'});
navigator.geolocation?.getCurrentPosition(()=>console.error('knows the place'),()=>{});
location.href='mailto:x@example.com'})</script>`,
		"stuck.html": `<!doctype html><script>addEventListener('load',()=>{for(;;);})</script>`,
	})
	p := startPreviews(t)
	p.browsers = []string{browser}
	open := func(page string) ([]byte, view) {
		start := time.Now()
		data, found, err := p.photograph(bg, dir, page)
		t.Logf("%s in %v: %v %+v", page, time.Since(start).Round(time.Millisecond), err, found)
		if err != nil && page != "stuck.html" {
			t.Fatal(page, err)
		}
		return data, viewOf(page, found)
	}
	colour := func(data []byte, r, g, b uint32) bool {
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		x, y, z, _ := img.At(img.Bounds().Dx()/2, 300).RGBA()
		return img.Bounds().Dx() == 1280 && x>>8 == r && y>>8 == g && z>>8 == b
	}
	if data, v := open("in it/ü.html"); !colour(data, 0, 255, 0) || len(v.outside) == 0 || len(v.errors) > 0 {
		t.Errorf("the script did not run, or its attempts to get out were not noticed: %+v", v)
	}
	select {
	case p := <-hits:
		t.Error("the page reached the network:", p)
	default:
	}
	if data, v := open("3d.html"); !colour(data, 0, 0, 255) || len(v.errors) > 0 {
		t.Errorf("no 3D: %+v", v)
	}
	_, v := open("bad.html")
	all := strings.Join(v.errors, "\n")
	for _, want := range []string{"gone.js did not load", "pic.png did not load", "bg.png did not load", "Uncaught TypeError: Cannot set properties of null (setting 'onclick') (bad.html, line 4)", "nothere is not defined (bad.html, line 5)", "Uncaught (in promise) TypeError: odd"} {
		if !strings.Contains(all, want) {
			t.Errorf("not noticed: %s\nonly\n%s", want, all)
		}
	}
	if strings.Contains(all, "optional.png") || strings.Contains(all, "play()") || !slices.ContainsFunc(v.logged, func(s string) bool { return strings.Contains(s, `hm {"a":1}`) }) {
		t.Errorf("%+v", v)
	}
	for _, page := range []string{"talk.html", "module.html", "pushy.html"} {
		if _, v := open(page); len(v.errors)+len(v.outside)+len(v.logged) > 0 {
			t.Errorf("%s: %+v", page, v)
		}
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, "Downloads", "pairwren-test.txt")); err == nil {
		t.Error("the page saved a file")
	}
	lower(t, &pageTime, 8*time.Second)
	if data, v := open("stuck.html"); data != nil || len(v.errors) != 1 || !strings.Contains(v.errors[0], "did not finish loading") {
		t.Errorf("stuck: %d bytes, %+v", len(data), v)
	}
}
