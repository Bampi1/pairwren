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

const version = "0.2.2"

func main() {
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
		engine.undo = &undoStore{filepath.Join(cache, "Pairwren", "undo")}
	}
	srv := newServer(engine, filepath.Join(cfg, "Pairwren", "settings.json"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	go http.Serve(ln, srv.handler())
	// The token sits after "#", which browsers never send over the network.
	url := "http://" + ln.Addr().String() + "/#" + srv.token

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
