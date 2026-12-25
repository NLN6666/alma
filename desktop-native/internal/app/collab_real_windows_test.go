//go:build collabreal && !z3real

package app

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var collabWin *mygo.Window
var collabApp App
var collabPaint chan struct{}

// Run after stopping the isolated HTTPS fixture, never against a user site.
func TestCollabOffline(t *testing.T) {
	if os.Getenv("ALMA_COLLAB_OFFLINE") != "1" {
		t.Skip("requires the stopped localhost:5445 fixture")
	}
	s := &collabApp.collab
	failed := make(chan struct{}, 1)
	collabWin.Update(func() {
		s.panel, s.shown = "https://localhost:5445/", true
		collabApp.collabConnect()
		if s.view != nil {
			s.oauth = true // load failed while the login redirect was in progress
			s.view.Page().OnDidFailLoad(func(*mygo.LoadError) { failed <- struct{}{} })
		}
	})
	select {
	case <-failed:
	case <-time.After(10 * time.Second):
		t.Fatal("no network failure notification")
	}
	showCollab(t, false)
	showCollab(t, true)
	checked := make(chan struct{})
	collabWin.Update(func() {
		if s.ready || s.oauth || s.pending.ID != "" || s.status == "" {
			t.Error("offline page retained capabilities or lost its failure reason")
		}
		s.close()
		close(checked)
	})
	<-checked
}

func showCollab(t *testing.T, shown bool) {
	t.Helper()
	done := make(chan struct{})
	collabWin.Update(func() {
		collabApp.collab.shown = shown
		collabPaint = done
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("missing native frame")
	}
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "alma-collab-")
	if err != nil {
		panic(err)
	}
	mygo.App.SetPath(mygo.PathUserData, dir)
	code := 1
	mygo.App.WhenReady(func() {
		collabWin = mygo.NewWindow(mygo.WindowOptions{
			Title: "Alma · CollabPanel test", Width: 820, Height: 600,
			Content: ui.View(func(c *ui.Context) {
				if collabApp.collab.shown {
					collabApp.collabPane(c, paletteLightCanvas)
				}
				if collabPaint != nil {
					close(collabPaint)
					collabPaint = nil
				}
			}),
		})
		collabApp.win = collabWin
		go func() {
			code = m.Run()
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		fmt.Println(err)
		code = 1
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

// ALMA_COLLAB_JS points at the standalone ES module compiled from the
// CollabPanel checkout's src/frontend/src/alma.ts. No server or user data.
func TestCollabReal(t *testing.T) {
	js, err := os.ReadFile(os.Getenv("ALMA_COLLAB_JS"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(fn func()) {
		done := make(chan struct{})
		collabWin.Update(func() { fn(); close(done) })
		<-done
	}
	s := &collabApp.collab
	v, err := collabWin.NewWebView(mygo.WebViewOptions{Page: mygo.PageOptions{Untrusted: true, Session: mygo.NewEphemeralSession()}})
	if err != nil {
		t.Fatal(err)
	}
	defer run(s.close)
	const base = "https://panel.invalid/"
	const foreign = "https://other.invalid/"
	messages := make(chan string, 16)
	p := v.Page()
	run(func() {
		s.panel, s.shown = base, true
		s.attach(v)
		p.OnWebMessage(func(src, body string) {
			if len(body) > 1000 || body == "frame" {
				messages <- "unexpected frame or oversize"
			} else if body == "light" || body == "foreign" || body == "draft" {
				messages <- src + body
			}
		})
	})
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-messages:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
			t.Log(got)
		case <-time.After(15 * time.Second):
			run(func() { t.Log(s.status, s.generation, p.URL()) })
			t.Fatal("missing", want)
		}
	}
	html := `<!doctype html><meta charset="utf-8"><link rel="icon" href="data:,">
<input value="中文草稿"><iframe srcdoc="<script>chrome.webview.postMessage('web:frame')</script>"></iframe>
<script type="module">` + string(js) + `
const send = text => chrome.webview.postMessage("web:" + text)
send("x".repeat(4093))
connectAlma(window, send, () => { send("draft"); return false }, () => { send("workspace"); return "opened" })
</script>`
	p.LoadHTML(html, base)
	expect(base + "light")
	var gen int
	run(func() {
		gen = s.generation
		s.send("canLeave", "")
	})
	expect(base + "draft")
	for range 10 {
		showCollab(t, false)
		showCollab(t, true)
	}
	value, err := p.Eval(`document.querySelector('input').value`)
	if err != nil || value != "中文草稿" {
		t.Fatal(value, err)
	}
	run(func() {
		if s.view != v || !s.ready || s.pending.ID != "" || s.generation != gen {
			t.Error("cancel or hiding lost the live document")
		}
	})
	p.LoadHTML(`<link rel="icon" href="data:,"><script>chrome.webview.postMessage("web:foreign")</script>`, foreign)
	expect(foreign + "foreign")
	run(func() {
		if s.ready || s.generation == gen {
			t.Error("cross-origin navigation retained handshake")
		}
		s.gitea = foreign
		if !s.allow(foreign + "login/oauth/authorize?redirect_uri=https%3A%2F%2Fpanel.invalid%2Fauth%2Fgitea%2Fcallback") {
			t.Error("configured authorization was blocked")
		}
	})
	// Like a history return, LoadHTML omits OnWillNavigate and the OAuth callback.
	p.LoadHTML(html, base)
	expect(base + "light")
	run(func() {
		if s.oauth || !s.allow(base+"workspace") {
			t.Error("return to the workbench left navigation locked")
		}
	})
}
