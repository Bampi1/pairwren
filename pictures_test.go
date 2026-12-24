package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPNG(c color.Color) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := range 64 {
		img.Set(i%8, i/8, c)
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func withStores(t *testing.T, r Runner) *Engine {
	t.Helper()
	p, err := newPictures()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	e := newEngine(r)
	e.pictures, e.undo = p, &undoStore{filepath.Join(t.TempDir(), "undo")}
	return e
}

func TestSplitShowings(t *testing.T) {
	rest, all := splitShowings("Done.\n\n**SHOW PAGE:** `index.html`\r\n- SHOW PICTURE: a b/c.png\nVERDICT: APPROVED")
	if rest != "Done.\n\nVERDICT: APPROVED" || len(all) != 2 || all[0] != (showing{true, "index.html"}) || all[1] != (showing{false, "a b/c.png"}) {
		t.Errorf("%q %+v", rest, all)
	}
	if rest, all := splitShowings("I will SHOW PAGE: later"); all != nil || rest != "I will SHOW PAGE: later" {
		t.Errorf("%q %+v", rest, all)
	}
}

func TestShowStaysInProject(t *testing.T) {
	e := withStores(t, nil)
	outside, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.png"), testPNG(color.White), 0o644)
	os.WriteFile(filepath.Join(dir, "ok.png"), testPNG(color.White), 0o644)
	os.WriteFile(filepath.Join(dir, "fake.png"), []byte("PASSWORD=1"), 0o644)
	os.WriteFile(filepath.Join(dir, "logo.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o644)
	os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(dir, "link.png"))
	for name, want := range map[string]bool{"ok.png": true, "logo.svg": true, filepath.Join(dir, "ok.png"): true,
		"fake.png": false, "missing.png": false, "link.png": false, filepath.Join(outside, "secret.png"): false,
		"../" + filepath.Base(outside) + "/secret.png": false} {
		if _, _, err := e.pictures.show(bg, dir, showing{path: name}); (err == nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := e.pictures.show(bg, dir, showing{page: true, path: "ok.png"}); err == nil {
		t.Error("opened something that is not a page")
	}
}

func TestPicturesReachBothAgents(t *testing.T) {
	f := &fake{replies: []string{"plan", "fine", "Built.\nSHOW PICTURE: art.png\nSHOW PICTURE: art.png", "VERDICT: APPROVED\nSHOW PICTURE: ../x.png"}}
	run := func(ctx context.Context, tn Turn, sink Sink) (Result, error) {
		res, err := f.run(ctx, tn, sink)
		sink("text", res.Text)
		return res, err
	}
	e := withStores(t, run)
	s := planned()
	s.Dir = t.TempDir()
	os.WriteFile(filepath.Join(s.Dir, "art.png"), testPNG(color.Black), 0o644)
	id, err := e.pictures.add(testPNG(color.White), false)
	if err != nil {
		t.Fatal(err)
	}
	if e.Start(s, "x", Attached{Pictures: []string{"../../etc/passwd"}}) == nil {
		t.Fatal("took an id it never gave out")
	}
	if err := e.Start(s, "", Attached{Pictures: []string{id}}); err != nil {
		t.Fatal(err)
	}
	if end := finish(t, e); !end.OK {
		t.Fatalf("%+v", end)
	}
	for i, want := range []int{1, 1, 0, 0} {
		if len(f.turns[i].Pictures) != want {
			t.Errorf("turn %d got %d pictures", i, len(f.turns[i].Pictures))
		}
	}
	if !strings.Contains(f.turns[1].Prompt, "attached a picture") {
		t.Error("the picture was not mentioned")
	}
	shown := 0
	for _, ev := range e.since(0) {
		if ev.Type == "picture" {
			shown++
		}
		if ev.Type == "text" && strings.Contains(ev.Text, "SHOW") {
			t.Errorf("raw text shown: %q", ev.Text)
		}
	}
	if shown != 1 || strings.Contains(f.turns[3].Prompt, "SHOW PICTURE: art") {
		t.Errorf("%d pictures shown", shown)
	}
}

func TestPictureArgs(t *testing.T) {
	c := strings.Join(buildArgs(Turn{Agent: Claude, Pictures: []string{"p.png"}}, false), " ")
	if !strings.HasSuffix(c, "--input-format stream-json") || strings.Contains(c, "p.png") {
		t.Error(c)
	}
	x := strings.Join(buildArgs(Turn{Agent: Codex, Pictures: []string{"p.png", "q.png"}, Session: "s"}, false), " ")
	if !strings.HasSuffix(x, "resume s --image=p.png --image=q.png -") {
		t.Error(x)
	}
}

func TestPictureServer(t *testing.T) {
	e := withStores(t, nil)
	s := newServer(e, filepath.Join(t.TempDir(), "s.json"))
	h := s.handler()
	do := func(method, path, token string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("X-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if do("POST", "/api/picture", "", testPNG(color.White)).Code != http.StatusForbidden {
		t.Error("no token needed")
	}
	for _, bad := range []string{"text", `<svg xmlns="x"><script/></svg>`, "<html>"} {
		if do("POST", "/api/picture", s.token, []byte(bad)).Code == http.StatusOK {
			t.Errorf("accepted %q", bad)
		}
	}
	w := do("POST", "/api/picture", s.token, testPNG(color.White))
	var got struct{ ID string }
	if json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || got.ID == "" {
		t.Fatal(w.Body)
	}
	w = do("GET", "/api/picture/"+got.ID, s.token, nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Error(w.Code, w.Header())
	}
	if do("GET", "/api/picture/..%2f..%2fs.json", s.token, nil).Code != http.StatusNotFound {
		t.Error("served something else")
	}
}

func TestEngineUndo(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a": "1"})
	n := 0
	var prompts []string
	stop := make(chan struct{})
	e := withStores(t, func(ctx context.Context, tn Turn, _ Sink) (Result, error) {
		prompts = append(prompts, tn.Prompt)
		if tn.Write {
			n++
			os.WriteFile(filepath.Join(dir, "a"), []byte("ai"), 0o644)
			if n == 2 { // the second build is stopped in the middle
				close(stop)
				<-ctx.Done()
				return Result{}, ctx.Err()
			}
		}
		return Result{Text: "VERDICT: APPROVED", Session: tn.Agent}, nil
	})
	s := planned()
	s.Dir = dir
	undo := func() {
		t.Helper()
		pl, err := e.UndoPlan(bg, dir)
		if err != nil || len(pl.Changes) != 1 {
			t.Fatal(pl, err)
		}
		if err := e.Undo(dir, pl.ID); err != nil {
			t.Fatal(err)
		}
	}
	if end := runToEnd(t, e, s); !end.Undo {
		t.Fatalf("%+v", end)
	}
	undo()
	same(t, "undo", read(t, dir), map[string]string{"a": "1"})
	seen := len(prompts)
	if err := e.Start(s, "again", Attached{}); err != nil {
		t.Fatal(err)
	}
	<-stop
	if _, err := e.UndoPlan(bg, dir); err != errBusy {
		t.Error("undo during a build:", err)
	}
	e.Stop()
	if !strings.Contains(prompts[seen], "The user undid your last build") || !strings.Contains(prompts[seen+1], "- a") {
		t.Error("the agents were not told")
	}
	if end := finish(t, e); !end.Undo {
		t.Errorf("a stopped build cannot be undone: %+v", end)
	}
	undo()
	same(t, "undo after stop", read(t, dir), map[string]string{"a": "1"})
}

// Uses a real browser. Run with PAIRWREN_REAL_PAGE=1.
func TestRealPage(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_PAGE") == "" {
		t.Skip("set PAIRWREN_REAL_PAGE to run")
	}
	hits := make(chan string, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits <- r.URL.Path }))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "my page #1 & 50%")
	write(t, dir, map[string]string{"in.html": `<body style="margin:0;background:#ff0000"><img src="` + srv.URL + `/img"><script>
document.body.style.background='#00ff00';fetch('` + srv.URL + `/fetch').catch(()=>{});navigator.sendBeacon('` + srv.URL + `/beacon','x')</script>`})
	data, err := photograph(bg, filepath.Join(dir, "in.html"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.At(img.Bounds().Dx()/2, 300).RGBA(); r != 0 || g != 0xffff || b != 0 {
		t.Errorf("colour %x %x %x: the script did not run", r, g, b)
	}
	if img.Bounds().Dx() != 1280 {
		t.Error(img.Bounds())
	}
	select {
	case p := <-hits:
		t.Error("the page reached the network:", p)
	default:
	}
}
