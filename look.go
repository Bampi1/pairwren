package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// view is a page as it looks in a browser.
type view struct {
	page    string
	id      string   // its picture
	errors  []string // what is wrong with the page
	logged  []string // what else the browser said
	outside []string // what it could not load from the internet
	why     string   // no browser could open it here, and this is why
}

// browserFlags are for each browser that takes a picture.
func browserFlags(host string) []string {
	// The only ways out of this browser are our own server and the libraries, so
	// a page that nobody has looked at cannot send anything from the project out.
	rules, bypass := "MAP * ~NOTFOUND", "<-loopback>"
	for _, h := range append([]string{host}, libraries...) {
		rules += ", EXCLUDE " + h
		bypass += ";" + h
	}
	return []string{
		"--hide-scrollbars", "--no-first-run", "--disable-extensions",
		// Drawn by the processor, which works on every PC. The last one allows that for 3D.
		"--disable-gpu", "--use-angle=swiftshader", "--enable-unsafe-swiftshader",
		"--host-resolver-rules=" + rules, "--proxy-server=127.0.0.1:9", "--proxy-bypass-list=" + bypass,
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-background-networking", "--mute-audio",
	}
}

// browserCommand is how a browser takes a picture of a page.
func browserCommand(ctx context.Context, browser, host, page, out, profile string) *exec.Cmd {
	flags := browserFlags(host)
	if self, err := os.Executable(); err == nil && self == browser {
		cmd := exec.CommandContext(ctx, browser, pictureArg, page, out, profile)
		// It gives these to WebView2, which must not stop drawing because nobody can see it.
		flags = append(flags, "--disable-features=CalculateNativeWinOcclusion", "--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding")
		for i, f := range flags {
			if strings.Contains(f, " ") {
				flags[i] = `"` + f + `"`
			}
		}
		cmd.Env = append(os.Environ(), "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS="+strings.Join(flags, " "))
		return cmd
	}
	return exec.CommandContext(ctx, browser, append([]string{
		"--headless", "--screenshot=" + out, "--window-size=1280,800", "--virtual-time-budget=4000", "--user-data-dir=" + profile, "--no-default-browser-check",
		"--do-not-de-elevate", // or it starts again on its own if Pairwren runs as administrator
	}, append(flags, page)...)...)
}

// pictureArg makes Pairwren take a picture instead of opening its window.
const pictureArg = "--picture"

// playCamera does that, if it was started for it.
func playCamera(args []string) {
	if len(args) == 5 && args[1] == pictureArg {
		os.Exit(takePicture(args[2], args[3], args[4]))
	}
}

var (
	errNoPicture = errors.New("there is no picture of the page")
	pageTime     = 40 * time.Second // to load, before a page counts as stuck. Tests lower it
	startTime    = 30 * time.Second // for a browser to start
	patience     = time.Minute      // with browsers that do not work, until the app closes
)

// badBrowser is a failure of the browser and not of the page, so another browser
// may do better.
type badBrowser string

func (b badBrowser) Error() string { return string(b) }

// photograph opens a page of a project in a hidden browser. It returns a picture
// of it, and what the browser reported in the first few seconds. A browser can be
// missing, blocked or broken, so the next one gets a try when one fails.
func (p *previews) photograph(ctx context.Context, dir, page string) ([]byte, []finding, error) {
	p.mu.Lock()
	if p.browsers == nil {
		p.browsers = browsers()
	}
	try, why := slices.Clone(p.browsers), p.why
	if p.wasted > patience {
		try = nil
	}
	p.mu.Unlock()
	if len(try) > 0 {
		why = nil
	}
	for _, browser := range try {
		start := time.Now()
		png, found, err := p.shoot(ctx, browser, dir, page)
		if bad := badBrowser(""); !errors.As(err, &bad) || ctx.Err() != nil {
			return png, found, err
		}
		why = append(why, err.Error())
		p.mu.Lock()
		p.wasted += time.Since(start)
		if i := slices.Index(p.browsers, browser); i >= 0 { // the next picture starts with another one
			p.browsers = append(slices.Delete(p.browsers, i, i+1), browser)
		}
		p.why = why
		p.mu.Unlock()
	}
	if why == nil {
		why = []string{"No browser was found that can take one"}
	}
	return nil, nil, errors.New(strings.Join(why, "\n"))
}

// shoot does it with this browser.
func (p *previews) shoot(ctx context.Context, browser, dir, page string) ([]byte, []finding, error) {
	tmp, err := os.MkdirTemp("", "pairwren-page-")
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if os.RemoveAll(tmp) != nil {
			go removeSoon(tmp)
		}
	}()
	s := p.add(dir, true)
	defer p.remove(s)
	ctx, cancel := context.WithTimeout(ctx, pageTime)
	defer cancel()
	late := time.AfterFunc(startTime, func() {
		if !s.asked() {
			cancel()
		}
	})
	defer late.Stop()
	out := filepath.Join(tmp, "page.png")
	cmd := browserCommand(ctx, browser, s.name+".localhost", p.url(s, page), out, filepath.Join(tmp, "profile"))
	prepare(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	data, err := os.ReadFile(out)
	failed := "made no picture"
	switch {
	case !s.asked(): // so a picture could only show an error of the browser itself
		failed = "did not open the page"
	case err == nil:
		return data, s.findings(), nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.report(finding{Kind: "error", Text: "The page did not finish loading. It may be stuck in a loop"})
		return nil, s.findings(), errNoPicture
	}
	if runErr != nil {
		failed += " (" + runErr.Error() + ")"
	}
	return nil, nil, badBrowser(strings.TrimSuffix(filepath.Base(browser), ".exe") + " " + failed)
}

// removeSoon removes a folder that a browser may still be letting go of.
func removeSoon(dir string) {
	for range 40 {
		time.Sleep(250 * time.Millisecond)
		if os.RemoveAll(dir) == nil {
			return
		}
	}
}

func viewOf(page string, found []finding) view {
	v := view{page: page}
	add := func(list *[]string, text string) {
		if len(*list) < 10 && !slices.Contains(*list, text) {
			*list = append(*list, text)
		}
	}
	for _, f := range found {
		text := strings.Join(strings.Fields(f.Text), " ")
		if f.File != "" && f.Line > 0 {
			text += fmt.Sprintf(" (%s, line %d)", f.File, f.Line)
		}
		switch f.Kind {
		case "error", "missing":
			add(&v.errors, text)
		case "outside":
			add(&v.outside, text)
		default:
			add(&v.logged, text)
		}
	}
	return v
}

// look opens a page and shows the user a picture of it. Without a picture, the
// user still gets the page.
func (e *Engine) look(ctx context.Context, at *workplace, agent, name string) (view, error) {
	f, name, err := inProject(at.dir, name)
	if err != nil {
		return view{page: name}, errNotInProject
	}
	f.Close()
	if !isPage(name) {
		return view{page: name}, errors.New("it is not an HTML page")
	}
	if root, err := os.OpenRoot(at.dir); err == nil {
		waiting := needsBuild(root, name)
		root.Close()
		if waiting {
			return view{page: name}, errors.New("this page only works after a build step")
		}
	}
	v, err := view{page: name}, errNoPicture
	if e.photograph != nil && e.pictures != nil {
		var png []byte
		var found []finding
		png, found, err = e.photograph(ctx, at.dir, name)
		v = viewOf(name, found)
		if err == nil {
			v.id, err = e.pictures.add(png, false)
		}
	}
	if ctx.Err() != nil {
		return v, ctx.Err()
	}
	if err != nil && len(v.errors) == 0 {
		v.why = err.Error()
	}
	if at.race {
		return v, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.page = name
	ev := Event{Type: "picture", Agent: agent, Text: name, Page: name, Errors: v.errors, Why: v.why}
	if v.id != "" {
		ev.Pictures = []string{v.id}
	}
	e.emitLocked(ev)
	e.keepState()
	return v, nil
}

// show carries out what an agent asked to show, and returns the pages.
func (e *Engine) show(ctx context.Context, at *workplace, agent string, all []showing) []view {
	var views []view
	seen := map[showing]bool{}
	for _, s := range all {
		if seen[s] || len(seen) == maxPicturesInStep || ctx.Err() != nil {
			continue
		}
		seen[s] = true
		var name string
		var err error
		if s.page {
			var v view
			if v, err = e.look(ctx, at, agent, s.path); err == nil {
				views = append(views, v)
			}
			name = v.page
		} else if !at.race && e.pictures != nil { // a picture could give away whose version it is
			var id string
			if id, name, err = e.pictures.file(at.dir, s.path); err == nil {
				e.emit(Event{Type: "picture", Agent: agent, Text: name, Pictures: []string{id}})
			}
		}
		if err != nil && ctx.Err() == nil {
			e.emit(Event{Type: "tool", Agent: agent, Text: "Could not show " + name + ": " + err.Error(), Racing: at.race})
		}
	}
	return views
}

var webFile = []string{".html", ".htm", ".js", ".mjs", ".css", ".json", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".wasm", ".glb", ".gltf", ".mp3", ".wav", ".ogg", ".woff2"}

// views makes sure that a page is looked at after it changed, also when the
// agent did not ask for that.
func (e *Engine) views(ctx context.Context, s Settings, agent string, res Result) []view {
	at, r := e.workplace(ctx, s), recorderOf(ctx)
	changed := res.Files
	switch {
	case at.race:
		changed = differing(at.before, at.after)
	case r.known():
		if r.looked.Files != nil && len(differing(r.looked, r.c.After)) == 0 {
			return res.Views // nothing new to see
		}
		r.looked = r.c.After
		changed = r.changed()
	}
	if len(res.Views) > 0 || ctx.Err() != nil {
		return res.Views
	}
	page := e.pageFor(ctx, at, changed)
	if page == "" {
		return nil
	}
	v, err := e.look(ctx, at, agent, page)
	if err != nil {
		return nil
	}
	return []view{v}
}

// pageFor picks the page that shows a change, or "" if none does.
func (e *Engine) pageFor(ctx context.Context, at *workplace, changed []string) string {
	var web []string
	for _, f := range changed {
		if filepath.IsAbs(f) {
			rel, err := filepath.Rel(at.dir, f)
			if err != nil {
				continue
			}
			f = filepath.ToSlash(rel)
		}
		if slices.Contains(webFile, strings.ToLower(path.Ext(f))) {
			web = append(web, f)
		}
	}
	if web == nil {
		return ""
	}
	pages, _ := pagesIn(ctx, at.dir)
	e.mu.Lock()
	last := e.page
	e.mu.Unlock()
	if slices.Contains(pages, last) {
		return last
	}
	for _, p := range pages {
		if slices.Contains(web, p) {
			return p
		}
	}
	for _, p := range pages { // a page above or beside the changed file
		if slices.ContainsFunc(web, func(f string) bool { return path.Dir(p) == "." || strings.HasPrefix(f, path.Dir(p)+"/") }) {
			return p
		}
	}
	return ""
}

// problems lists what is certainly wrong with the pages. An error can also come
// from a library that did not load, and then nobody has to fix it.
func problems(views []view) string {
	out := ""
	for _, v := range views {
		if len(v.outside) > 0 {
			continue
		}
		for _, text := range v.errors {
			out += "- " + v.page + ": " + text + "\n"
		}
	}
	return out
}

// whatItLooksLike gives a reviewer the pictures of the pages, and says what the
// browser reported.
func (e *Engine) whatItLooksLike(reviewer string, views []view) string {
	out := ""
	for _, v := range views {
		if v.why != "" {
			out += "\n\nPairwren could not try " + v.page + " in a browser on this PC, so also look for mistakes that only show when it runs."
			continue
		}
		out += "\n\nPairwren opened " + v.page + " in a browser, without clicking anything."
		if file, _, ok := e.pictures.find(v.id); ok {
			e.mu.Lock()
			e.unseen[reviewer] = append(e.unseen[reviewer], file)
			e.mu.Unlock()
			out += " A picture of it comes with this message."
		}
		list := func(title string, items []string) {
			if len(items) > 0 {
				out += "\n" + title + "\n- " + strings.Join(items, "\n- ")
			}
		}
		if len(v.errors)+len(v.logged)+len(v.outside) == 0 {
			out += " The browser reported no errors."
		}
		list("The browser reported these errors:", v.errors)
		list("It also logged:", v.logged)
		list("It could not load these from the internet. The preview only allows well-known libraries, unless the user agrees to more:", v.outside)
	}
	return out
}
