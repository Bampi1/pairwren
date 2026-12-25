// Pairwren lets Claude and ChatGPT work on the same project together.
package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const version = "0.3.1"

func main() {
	playCamera(os.Args)
	cfg, err := os.UserConfigDir()
	if err != nil {
		cfg = os.TempDir()
	}
	engine := newEngine(runCLI)
	engine.attention = flashWindow
	engine.limit = readLimit
	if pics, err := newPictures(); err == nil {
		engine.pictures = pics
		defer pics.close()
	}
	cache, err := os.UserCacheDir() // LOCALAPPDATA, which does not sync
	if err == nil {
		bringOver(cfg, cache)
		ours := filepath.Join(cache, "Pairwren")
		engine.undo = &undoStore{filepath.Join(ours, "undo")}
		engine.chats = &chatStore{filepath.Join(ours, "chats")}
		engine.races = &raceStore{dir: filepath.Join(ours, "race"), score: filepath.Join(ours, "score.json")}
		go engine.races.tidy()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	app := "http://" + ln.Addr().String()
	if pages, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
		engine.previews = newPreviews(pages, app)
		engine.photograph = engine.previews.photograph
		go http.Serve(pages, engine.previews)
	}
	srv := newServer(engine, filepath.Join(cfg, "Pairwren", "settings.json"))
	go http.Serve(ln, srv.handler())
	// The token sits after "#", which browsers never send over the network.
	url := app + "/#" + srv.token

	if os.Getenv("PAIRWREN_BROWSER") != "" || !openWindow(url) {
		openBrowser(url)
		waitForBrowser(srv)
	}
	engine.Stop()
}

// waitForBrowser returns once the page has been closed for a while.
func waitForBrowser(s *Server) {
	idle := 0
	for idle < 60 {
		time.Sleep(time.Second)
		if s.clients.Load() == 0 {
			idle++
		} else {
			idle = 0
		}
	}
}

// windowSize is how wide or high the window opens: what suits it on a normal
// screen, larger on a sharp one, and never larger than the screen has room for.
func windowSize(wanted, least, dpi, screen uint) uint {
	size := wanted * dpi / 96
	if screen > 0 {
		size = min(size, max(screen*88/100, min(least*dpi/96, screen)))
	}
	return size
}
