package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiagNasty(t *testing.T) {
	if os.Getenv("DIAG_NASTY") == "" {
		t.Skip()
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"calm.html":  `<!doctype html><body style="background:#00ff00">calm`,
		"other.html": `<!doctype html><title>OTHER</title><body style="background:#ff00ff">another window`,
		"nasty.html": `<!doctype html><title>nasty</title><body style="background:#00ff00"><script>
const log = m => console.error('nasty ' + m), link = o => { const a = Object.assign(document.createElement('a'), o); document.body.append(a); a.click() };
addEventListener('load', () => {
  const tries = {
    place: () => navigator.geolocation.getCurrentPosition(() => log('place yes'), e => log('place ' + e.code + ' ' + e.message)),
    camera: () => navigator.mediaDevices.getUserMedia({ audio: true, video: true }).then(() => log('camera yes'), e => log('camera ' + e.name)),
    notify: () => Notification.requestPermission().then(r => log('notify ' + r)),
    clip: () => navigator.clipboard.readText().then(() => log('clip yes'), e => log('clip ' + e.name)),
    midi: () => navigator.requestMIDIAccess({ sysex: true }).then(() => log('midi yes'), e => log('midi ' + e.name)),
    open: () => log('open ' + !!open('other.html', '_blank', 'width=500,height=400')),
    download: () => link({ href: 'data:text/plain,hello', download: 'nasty.txt' }),
    blank: () => link({ href: 'other.html', target: '_blank' }),
    print: () => { const f = document.createElement('iframe'); document.body.append(f); setTimeout(() => f.contentWindow.print(), 300); setTimeout(() => log('alert ' + f.contentWindow.confirm('hello from a frame')), 700) },
    mail: () => setTimeout(() => link({ href: 'mailto:x@example.com' }), 1000),
    settings: () => setTimeout(() => location.href = 'ms-settings:display', 1300),
  };
  for (const [k, f] of Object.entries(tries)) try { f() } catch (e) { log(k + ' threw ' + e.message) }
});
</script>`,
	})
	p := startPreviews(t)
	lower(t, &pageTime, 12*time.Second)
	for _, browser := range browsers() {
		for _, page := range []string{"calm.html", "nasty.html"} {
			p.browsers, p.wasted = []string{browser}, 0
			start := time.Now()
			data, found, err := p.photograph(bg, dir, page)
			t.Logf("%s %s from %s in %v: %d bytes, %v", filepath.Base(browser), page, start.Format("15:04:05.0"), time.Since(start).Round(time.Millisecond), len(data), err)
			for _, f := range found {
				t.Logf("    %+v", f)
			}
			time.Sleep(time.Second)
		}
	}
	home, _ := os.UserHomeDir()
	files, _ := filepath.Glob(filepath.Join(home, "Downloads", "*"))
	t.Log("downloads:", files)
}
