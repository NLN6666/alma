//go:build collabreal && !z3real

package app

import (
	"encoding/json"
	"github.com/egoist/mygo"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCollabLive(t *testing.T) {
	if os.Getenv("P0_USER_PW") == "" {
		t.Skip("requires temporary fixture")
	}
	run := func(fn func()) { done := make(chan struct{}); collabWin.Update(func() { fn(); close(done) }); <-done }
	s := &collabApp.collab
	const base = "https://localhost:5445/"
	const git = "https://gitea.dev.localhost:3443/"
	run(func() { s.panel = base; s.gitea = git; s.shown = true; collabApp.collabConnect() })
	defer run(s.close)
	var p *mygo.Page
	run(func() {
		if s.view != nil {
			p = s.view.Page()
		}
	})
	if p == nil {
		t.Fatal("view unavailable")
	}
	step := func(name, condition, action string) {
		t.Helper()
		start := time.Now()
		for time.Since(start) < 10*time.Second {
			ok, err := p.Eval(`Boolean(` + condition + `)`)
			if err == nil && ok == true {
				t.Log(name, time.Since(start).Milliseconds())
				if action != "" {
					if _, err = p.Eval(action); err != nil {
						t.Log("page changed during action")
					}
				}
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
		run(func() { t.Log(s.status, s.ready, s.oauth) })
		v, _ := p.Eval(`location.origin+location.pathname+' '+Array.from(document.querySelectorAll('button,a,input')).map(el=>el.id||el.name||el.title||el.textContent.trim().slice(0,18)).slice(0,30).join(',')`)
		t.Fatal(name, v)
	}
	click := func(sel string) {
		step(sel, `document.querySelector('`+sel+`')`, `document.querySelector('`+sel+`').click()`)
	}
	fill := func(site, sel, key string) {
		val, _ := json.Marshal(os.Getenv(key))
		step(sel, `location.origin+'/'==='`+site+`' && document.querySelector('`+sel+`')`, `if(location.origin+'/'==='`+site+`'){const el=document.querySelector('`+sel+`'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(el,`+string(val)+`);el.dispatchEvent(new Event('input',{bubbles:true}))}`)
	}
	navigate := func(route string) {
		if err := p.LoadURL(base + route); err != nil {
			t.Fatal(err)
		}
	}
	fill(base, `input[name=userName]`, "P0_USER")
	fill(base, `input[name=password]`, "P0_USER_PW")
	click(`button.login-submit`)
	step("integrated", `document.querySelector('.app-shell') && !document.querySelector('.sidebar-profile')`, ``)
	run(func() {
		if !s.ready {
			t.Error("host handshake missing")
		}
	})
	other, err := collabWin.NewWebView(mygo.WebViewOptions{Page: mygo.PageOptions{Untrusted: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Destroy()
	loaded := make(chan struct{}, 1)
	other.Page().OnDidFinishLoad(func() {
		select {
		case loaded <- struct{}{}:
		default:
		}
	})
	if err := other.Page().LoadURL(base); err != nil {
		t.Fatal(err)
	}
	select {
	case <-loaded:
	case <-time.After(8 * time.Second):
		t.Fatal("control view load")
	}
	control, err := other.Page().Eval(`fetch('/api/session').then(r=>r.status)`)
	if err != nil || control != float64(401) {
		t.Fatal("session isolation", control, err)
	}
	t.Log("ordinary view: 401")
	run(func() { s.send("navigate", "workspace") })
	step("workspace navigation", `location.pathname==='/workspace' && document.querySelector('a[href="/workspace"][aria-current]')`, ``)
	// WebView2 applies dialog settings on the next top-level navigation.
	cancelled := make(chan struct{}, 1)
	p.SetScriptDialogHandler(func(d *mygo.ScriptDialog) bool {
		if d.Type != "confirm" {
			return false
		}
		d.Answer(false, "")
		cancelled <- struct{}{}
		return true
	})
	navigate("projects/" + os.Getenv("P0_PROJECT") + "/canvas")
	step("canvas", `document.querySelector('.react-flow__node')`, ``)
	click(`.react-flow__controls-zoomin`)
	click(`.react-flow__node`)
	step("drawer", `document.querySelector('.task-drawer')?.innerText.includes('P0 合成任务')`, ``)
	step("drawer visible", `document.querySelector('.task-drawer')?.getBoundingClientRect().height>0`, `document.querySelector('.task-drawer').scrollIntoView({block:'start',behavior:'instant'})`)
	step("drawer painted", `document.querySelector('.task-drawer').getBoundingClientRect().top < innerHeight`, `new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))`)
	if shot := os.Getenv("P0_SHOT"); shot != "" {
		b, err := s.view.CapturePage()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shot, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	step("comments", `document.querySelector('#task-comments-title')`, `document.querySelector('#task-comments-title button[aria-expanded=false]')?.click()`)
	draft := `const el=document.querySelector('textarea[placeholder*="输入 @"]'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,'value').set.call(el,VALUE);el.dispatchEvent(new Event('input',{bubbles:true}))`
	step("comment draft", `document.querySelector('textarea[placeholder*="输入 @"]')`, strings.Replace(draft, "VALUE", "'未发送的中文草稿'", 1))
	run(func() { s.send("appearance", "dark") })
	step("dark theme", `document.documentElement.dataset.theme==='dark'`, ``)
	step("draft ready", `Array.from(document.querySelectorAll('button')).some(b=>b.textContent==='发表评论'&&!b.disabled)`, ``)
	run(func() { s.send("navigate", "workspace") })
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("navigation ignored comment draft")
	}
	p.SetScriptDialogHandler(nil)
	for range 10 {
		showCollab(t, false)
		start := time.Now()
		showCollab(t, true)
		t.Log("native return frame", time.Since(start))
	}
	step("preserved draft", `document.querySelector('textarea[placeholder*="输入 @"]')?.value==='未发送的中文草稿'`, strings.Replace(draft, "VALUE", "''", 1))
	step("retained drawer", `document.querySelector('.task-drawer')?.innerText.includes('P0 合成任务')`, ``)
	navigate("account")
	if os.Getenv("P0_LINKED") == "" {
		bind := func() {
			step("bind", `Array.from(document.querySelectorAll('button')).some(b=>b.textContent.includes('绑定 Gitea 账号'))`, `Array.from(document.querySelectorAll('button')).find(b=>b.textContent.includes('绑定 Gitea 账号')).click()`)
			fill(base, `section[aria-label="Gitea 登录"] input[type=password]`, "P0_USER_PW")
			click(`section[aria-label="Gitea 登录"] button[type=submit]`)
		}
		bind()
		fill(git, "#user_name", "P0_GIT")
		fill(git, "#password", "P0_GIT_PW")
		click(`form.ui button[type=submit]`)
		click(`button[name=granted][value=false]`)
		step("cancelled", `location.origin==='https://localhost:5445' && document.body.innerText.includes('尚未绑定')`, ``)
		result, _ := p.Eval(`document.querySelector('[role=alert]')?.innerText`)
		t.Log("cancel notice", result)
		bind()
		click(`#authorize-app`)
	}
	step("linked", `document.body.innerText.includes('已绑定 Gitea 账号')`, ``)
	click(`button[title="退出登录"]`)
	click(`a[href="/auth/gitea/login"]`)
	if os.Getenv("P0_LINKED") != "" {
		fill(git, "#user_name", "P0_GIT")
		fill(git, "#password", "P0_GIT_PW")
		click(`form.ui button[type=submit]`)
	}
	step("OAuth login", `document.querySelector('.app-shell') && !document.querySelector('.sidebar-profile')`, ``)
	click(`button[title="退出登录"]`)
	step("signed out", `document.querySelector('input[name=userName]') && !document.querySelector('.app-shell')`, ``)
	if !strings.HasPrefix(p.URL(), base) {
		t.Fatal("wrong final site")
	}
	run(func() { s.send("canLeave", "") })
	deadline := time.Now().Add(3 * time.Second)
	for !p.WebView().IsDestroyed() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !p.WebView().IsDestroyed() {
		t.Fatal("accepted close did not destroy dedicated view")
	}
}
