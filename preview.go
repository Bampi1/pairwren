package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The preview shows the project's own pages, which nobody may have looked at
// yet. So they run apart from the window:
//
//   - They come from a second server with another address, so the browser keeps
//     them away from the window, its token and its buttons.
//   - Each folder has a name that nobody can guess, and it changes at each start.
//   - Only files inside the folder are served, and no hidden ones such as .env.
//   - A page can load well-known libraries and fonts, but it cannot send anything
//     out, unless the user allows it to use the internet.

//go:embed ui/helper.js
var helperJS string

const ourPath = "/__pairwren/" // nothing in a project is called this

// libraries are the hosts that pages commonly load code, styles and fonts from.
var libraries = []string{
	"cdn.jsdelivr.net", "unpkg.com", "cdnjs.cloudflare.com", "esm.sh", "cdn.skypack.dev", "ajax.googleapis.com", "code.jquery.com",
	"cdn.tailwindcss.com", "maxcdn.bootstrapcdn.com", "stackpath.bootstrapcdn.com", "use.fontawesome.com", "fonts.googleapis.com", "fonts.gstatic.com",
	"cdn.babylonjs.com", "cdn.plot.ly", "d3js.org",
}

type previews struct {
	app  string // the window's address, the only place that may show a preview
	port string

	mu    sync.Mutex
	sites map[string]*site // by name

	browsers []string      // what can take a picture, the best one first. See photograph
	wasted   time.Duration // on those that could not
	why      []string      // and what went wrong
}

// site is one folder.
type site struct {
	name  string
	dir   string
	check bool // it is only opened by photograph, which wants to know what goes wrong

	mu    sync.Mutex
	net   bool              // the user lets its pages use the internet
	base  string            // the folder of the page that was opened last
	seen  map[string]string // what its pages asked for, and how it was then
	found []finding
}

// finding is something the browser reported about a page. See ui/helper.js.
type finding struct {
	Kind string `json:"kind"` // error, missing, outside or console
	Text string `json:"text"`
	File string `json:"file"`
	Line int    `json:"line"`
}

func newPreviews(ln net.Listener, app string) *previews {
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return &previews{app: app, port: port, sites: map[string]*site{}}
}

func (p *previews) add(dir string, check bool) *site {
	s := &site{name: strings.ToLower(rand.Text()), dir: dir, check: check, seen: map[string]string{}}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sites[s.name] = s
	return s
}

// open returns the site for a folder, which stays the same until the app closes.
func (p *previews) open(dir string) *site {
	p.mu.Lock()
	for _, s := range p.sites {
		if s.dir == dir && !s.check {
			p.mu.Unlock()
			return s
		}
	}
	p.mu.Unlock()
	return p.add(dir, false)
}

func (p *previews) remove(s *site) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sites, s.name)
}

// forget removes the sites of folders that are about to be deleted.
func (p *previews) forget(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, s := range p.sites {
		if s.dir == dir {
			delete(p.sites, name)
		}
	}
}

func (p *previews) host(s *site) string   { return s.name + ".localhost:" + p.port }
func (p *previews) origin(s *site) string { return "http://" + p.host(s) }

func (p *previews) url(s *site, page string) string {
	return p.origin(s) + (&url.URL{Path: "/" + page}).EscapedPath()
}

func (p *previews) policy(s *site) string {
	from := "'self' 'unsafe-inline' 'unsafe-eval' data: blob:"
	if s.online() {
		from += " https: wss: http://localhost:* http://127.0.0.1:* ws://localhost:* ws://127.0.0.1:*"
	} else {
		from += " https://" + strings.Join(libraries, " https://")
	}
	policy := "default-src " + from + "; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors "
	if s.check { // nobody is there to close another window, or to say where a download goes
		return policy + "'none'; sandbox allow-scripts allow-same-origin allow-forms allow-pointer-lock"
	}
	return policy + p.app
}

func (p *previews) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, ours := strings.CutSuffix(strings.ToLower(r.Host), ".localhost:"+p.port)
	p.mu.Lock()
	s := p.sites[name]
	p.mu.Unlock()
	if s == nil || !ours {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", p.policy(s))
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-DNS-Prefetch-Control", "off")
	h.Set("Cache-Control", "no-store")
	switch {
	case r.URL.Path == ourPath+"helper.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		config, _ := json.Marshal(map[string]any{"app": p.app, "check": s.check, "net": s.online()})
		fmt.Fprintf(w, "%s(%s);\n", strings.TrimSpace(helperJS), config)
	case r.URL.Path == ourPath+"report" && s.check && r.Method == http.MethodPost:
		var f finding
		if json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&f) == nil {
			s.report(f)
		}
	case r.Header.Get("Service-Worker") != "" || r.Method != http.MethodGet && r.Method != http.MethodHead:
		http.Error(w, "not possible in the preview", http.StatusMethodNotAllowed)
	default:
		s.serve(w, r)
	}
}

func (s *site) online() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.net
}

func (s *site) report(f finding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.found) < 30 && !slices.Contains(s.found, f) {
		s.found = append(s.found, f)
	}
}

// asked reports whether a browser has opened one of its pages.
func (s *site) asked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen) > 0
}

func (s *site) findings() []finding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.found)
}

func (s *site) serve(w http.ResponseWriter, r *http.Request) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	name := strings.Trim(path.Clean("/"+r.URL.Path), "/")
	f, info := openPlain(root, name)
	if f == nil {
		// A finished build of an app often expects its own folder to be the top one.
		s.mu.Lock()
		base := s.base
		s.mu.Unlock()
		if base != "" {
			if f, info = openPlain(root, path.Join(base, name)); f != nil {
				name = path.Join(base, name)
			}
		}
	}
	if f != nil && info.IsDir() {
		f.Close()
		if !strings.HasSuffix(r.URL.Path, "/") { // or its relative links would break
			http.Redirect(w, r, path.Base(name)+"/", http.StatusFound)
			return
		}
		name = path.Join(name, "index.html")
		f, info = openPlain(root, name)
	}
	s.mu.Lock()
	if len(s.seen) < 3000 {
		s.seen[name] = stateOf(info) // also what is not there, because it may come
	}
	s.mu.Unlock()
	if f == nil || !info.Mode().IsRegular() {
		if f != nil {
			f.Close()
		}
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	kind := webType(name)
	w.Header().Set("Content-Type", kind)
	if kind == "text/html" && info.Size() < 64<<20 {
		if raw, err := io.ReadAll(f); err == nil {
			if d := path.Dir(name); d != "." {
				s.mu.Lock()
				s.base = d
				s.mu.Unlock()
			}
			http.ServeContent(w, r, "", info.ModTime(), bytes.NewReader(withHelper(raw)))
		}
		return
	}
	http.ServeContent(w, r, "", info.ModTime(), f) // also answers requests for a part of a film or a song
}

var shortName = regexp.MustCompile(`~[0-9]`)

// plain reports whether a name is no hidden or special one. Windows has other
// names for the same file, such as "ENV~1" for ".env".
func plain(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if part != "." && (part == "" || part[0] == '.' || strings.ContainsAny(part, ":\\\x00") || shortName.MatchString(part)) {
			return false
		}
	}
	return true
}

// openPlain opens a file or folder that the preview may show.
func openPlain(root *os.Root, name string) (*os.File, fs.FileInfo) {
	if name == "" {
		name = "."
	}
	if !plain(name) {
		return nil, nil
	}
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, nil
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil
	}
	return f, info
}

var doctype = regexp.MustCompile(`(?is)^(\x{FEFF})?(\s|<!--.*?-->)*<!doctype[^>]*>`)

// withHelper adds our script as the first one. It stays on the same line, so
// that the lines in error messages are right.
func withHelper(page []byte) []byte {
	if bytes.HasPrefix(page, []byte{0xFF, 0xFE}) || bytes.HasPrefix(page, []byte{0xFE, 0xFF}) {
		return page // UTF-16
	}
	at := 0
	if m := doctype.FindIndex(page); m != nil {
		at = m[1]
	}
	tag := `<script src="` + ourPath + `helper.js"></script>`
	return slices.Concat(page[:at], []byte(tag), page[at:])
}

// webTypes are here because the list that Windows keeps can be wrong.
var webTypes = map[string]string{
	".html": "text/html", ".htm": "text/html", ".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css",
	".json": "application/json", ".map": "application/json", ".webmanifest": "application/manifest+json", ".wasm": "application/wasm",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".ico": "image/x-icon", ".bmp": "image/bmp",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".flac": "audio/flac",
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
	".txt": "text/plain", ".md": "text/plain", ".csv": "text/plain", ".xml": "application/xml", ".pdf": "application/pdf",
	".glb": "model/gltf-binary", ".gltf": "model/gltf+json",
}

func webType(name string) string {
	if t := webTypes[strings.ToLower(path.Ext(name))]; t != "" {
		return t
	}
	return "application/octet-stream"
}

func isPage(name string) bool { return webType(name) == "text/html" }

// stamp describes the files that the open page uses.
type stamp struct {
	Now     string `json:"now"`     // different once one of them is
	Changed bool   `json:"changed"` // one of them is not what the page got
}

func (s *site) stamp() stamp {
	s.mu.Lock()
	seen := maps.Clone(s.seen)
	s.mu.Unlock()
	var out stamp
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return out
	}
	defer root.Close()
	h := fnv.New64a()
	for _, name := range slices.Sorted(maps.Keys(seen)) {
		now := stateOf(nil)
		if info, err := root.Stat(filepath.FromSlash(name)); err == nil && plain(name) {
			now = stateOf(info)
		}
		fmt.Fprint(h, name, "\x00", now, "\x00")
		out.Changed = out.Changed || now != seen[name]
	}
	out.Now = strconv.FormatUint(h.Sum64(), 36)
	return out
}

func stateOf(info fs.FileInfo) string {
	if info == nil {
		return "missing"
	}
	return fmt.Sprint(info.Size(), info.ModTime().UnixNano())
}

// A page like these only works after a tool has turned it into another one.
var unbuilt = regexp.MustCompile(`(?i)<script[^>]+src\s*=\s*["']?[^"'\s>]+\.(tsx?|jsx|vue|svelte)\b|%PUBLIC_URL%|%sveltekit\.|<\?php|<%|\{%`)

func needsBuild(root *os.Root, name string) bool {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return true
	}
	defer f.Close()
	raw, _ := io.ReadAll(io.LimitReader(f, 256<<10))
	return unbuilt.Match(raw)
}

// pagesIn lists the pages of a project that a browser can open as they are,
// with the likely start page first. waiting says that there are only others.
func pagesIn(ctx context.Context, dir string) (pages []string, waiting bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	files := root.FS()
	// The top folder first and the deepest ones last, in case there are too many.
	for queue, looked := []string{"."}, 0; len(queue) > 0 && looked < 3000 && len(pages) < 200 && ctx.Err() == nil; looked++ {
		folder := queue[0]
		queue = queue[1:]
		entries, _ := fs.ReadDir(files, folder)
		slices.SortStableFunc(entries, func(a, b fs.DirEntry) int { return startRank(a.Name()) - startRank(b.Name()) })
		for _, e := range entries {
			name := path.Join(folder, e.Name())
			switch {
			case strings.HasPrefix(e.Name(), ".") || ignoredName(e.Name()):
			case e.IsDir():
				if strings.Count(name, "/") < 6 {
					queue = append(queue, name)
				}
			case isPage(name) && len(pages) < 200:
				if needsBuild(root, name) {
					waiting = true
				} else {
					pages = append(pages, name)
				}
			}
		}
	}
	return pages, waiting && len(pages) == 0
}

func startRank(name string) int {
	if strings.EqualFold(name, "index.html") {
		return 0
	}
	return 1
}

// Preview is what the window needs to show a project's pages.
type Preview struct {
	Origin  string   `json:"origin"`
	Pages   []string `json:"pages"`
	Page    string   `json:"page"` // the one to begin with
	Net     bool     `json:"net"`
	Waiting bool     `json:"waiting"` // its pages need a build step first
}

// place finds the folder for a preview: the project, or a version from a race.
func (e *Engine) previewDir(project, version string) (string, error) {
	if version == "" {
		if project == "" {
			return "", errors.New("Choose a project folder first.")
		}
		return filepath.Clean(project), nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.race == nil || e.race.places[version] == nil {
		return "", errors.New("This version is no longer here.")
	}
	return e.race.places[version].dir, nil
}

func (e *Engine) site(project, version string) (*site, error) {
	dir, err := e.previewDir(project, version)
	if err != nil {
		return nil, err
	}
	if e.previews == nil {
		return nil, errors.New("The preview could not start on this PC.")
	}
	return e.previews.open(dir), nil
}

func (e *Engine) Preview(ctx context.Context, project, version string) (Preview, error) {
	s, err := e.site(project, version)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{Origin: e.previews.origin(s)}
	out.Pages, out.Waiting = pagesIn(ctx, s.dir)
	out.Net = s.online()
	e.mu.Lock()
	last := e.page
	if e.dir != "" && filepath.Clean(e.dir) != filepath.Clean(project) {
		last = ""
	}
	e.mu.Unlock()
	if len(out.Pages) > 0 {
		if out.Page = out.Pages[0]; slices.Contains(out.Pages, last) {
			out.Page = last
		}
	} else {
		out.Pages = []string{}
	}
	return out, nil
}

// Allow lets the pages of a folder use the internet until the app closes.
func (e *Engine) Allow(project, version string, on bool) error {
	s, err := e.site(project, version)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.net = on
	return nil
}
