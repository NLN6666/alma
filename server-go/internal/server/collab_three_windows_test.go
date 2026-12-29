package server

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/collabcaller"
	"github.com/yetone/alma/server-go/internal/iabhost"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/router"
	"golang.org/x/sys/windows"
)

func TestG2ThreeRoutes(t *testing.T) {
	if os.Getenv("G2_DESKTOP") != "1" {
		t.Skip("local desktop integration")
	}
	// Observe even short-lived children, independently of the runner's audit.
	// No limits or termination policy are applied to this test process.
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		t.Fatal(err)
	}
	processes := func(t *testing.T) uint32 {
		t.Helper()
		var info struct {
			User, Kernel, PeriodUser, PeriodKernel int64
			Faults, Total, Active, Terminated      uint32
		}
		if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
			t.Fatal(err)
		}
		return info.Total
	}
	for _, mode := range []string{"node", "workspace"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ALMA_COLLAB_NATIVE", "1")
			t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
			t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-pass.json")
			f := newG1Host(t)
			for _, q := range []string{"UPDATE chat_threads SET id='bound',workspace_id='workspace',model='test:m'", "UPDATE workspaces SET id='workspace'", "UPDATE providers SET id='test'"} {
				if _, err := f.s.DB().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			h := iabhost.New(iabhost.Config{Idle: func() bool { return true }})
			f.s.Iab = h
			reg := router.New("")
			iabhost.Register(reg, h)
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == iabhost.HostPath {
					h.ServeHost(w, r)
					return
				}
				if r.Method != "POST" || r.URL.Path != "/api/iab/collab" {
					http.NotFound(w, r)
					return
				}
				posts.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || reg.Lookup(r).Handler(w, r, body, false) != nil {
					w.WriteHeader(403)
				}
			}))
			defer srv.Close()
			project, task := "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
			flag, read, comment, want := "0", "CollabRead", "CollabComment", "sample.pdf"
			readArgs, commentArgs := "{\"field\":\"attachments\"}", "{\"version\":\"2\",\"text\":\"denied\"}"
			cli := []string{"../../../bin/alma", "collab", "read"}
			if mode == "workspace" {
				flag, project, read, comment, want = "1", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "CollabReadWorkspace", "CollabWorkspaceComment", "节点实测"
				readArgs = fmt.Sprintf("{\"project\":%q,\"task\":%q}", project, task)
				commentArgs = strings.TrimSuffix(readArgs, "}") + ",\"text\":\"denied\"}"
				cli = []string{"../../../bin/alma", "collab", "task", project, task}
			}
			cmd := exec.CommandContext(t.Context(), "../../../g2-host.test.exe", "-test.run=^TestCollabSavedEdgeTurn$", "-test.v", "-test.timeout=50s")
			cmd.Env = append(os.Environ(), "G2_WRITE=1", "G2_THREE=1", "G2_WORKSPACE="+flag, "G2_HOST_PORT="+strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			scan := bufio.NewScanner(pipe)
			defer func() {
				c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+iabhost.HostPath, nil)
				if err == nil {
					c.CloseNow()
				}
				var counts string
				for scan.Scan() {
					line := scan.Text()
					if strings.HasPrefix(line, "service ") {
						counts = line
						t.Log(line)
					}
					if strings.Contains(line, "host op=") {
						t.Log(line)
					}
				}
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
				if !strings.Contains(counts, "lists=1 whoami=2 get_task=1 writes=0") || !strings.HasSuffix(counts, "commands=0") {
					t.Error("service counter mismatch")
				}
			}()
			for scan.Scan() {
				if strings.HasPrefix(scan.Text(), "fixture ") {
					break
				}
			}
			hello := strings.Fields(scan.Text())
			if len(hello) != 3 || !strings.HasPrefix(hello[1], "https://127.0.0.1:") {
				t.Fatal("bad local fixture")
			}
			der, err := base64.StdEncoding.DecodeString(hello[2])
			if err != nil {
				t.Fatal(err)
			}
			cert, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			trust := x509.NewCertPool()
			trust.AddCert(cert)
			transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trust}}
			defer transport.CloseIdleConnections()
			cfg := fmt.Sprintf("{\"mcpServers\":{\"panel\":{\"url\":%q,\"headers\":{\"Authorization\":\"Bearer cpat_test\"},\"authority\":{\"accountId\":\"11111111-1111-4111-8111-111111111111\",\"workspaceId\":\"workspace\",\"projectIds\":[%q]}}}}", hello[1], project)
			path := filepath.Join(f.root, "three.json")
			if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			f.s.MCP = &mcpclient.Manager{ConfigPath: path, HTTP: &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
			f.s.MCP.Initialize(t.Context())
			defer f.s.MCP.StopAll()
			deadline := time.Now().Add(5 * time.Second)
			for !h.Connected() {
				if time.Now().After(deadline) {
					t.Fatal("no host")
				}
				time.Sleep(time.Millisecond)
			}
			baseline := processes(t)
			search := func(name string) g1Call {
				return g1Call{"ToolSearch", fmt.Sprintf("{\"query\":%q,\"type\":\"builtin\"}", name)}
			}
			explicit := func(name string) g1Call {
				return g1Call{"ToolSearch", fmt.Sprintf("{\"query\":%q,\"type\":\"mcp\",\"server\":[\"panel\"]}", name)}
			}
			f.run(t, nil, "panel", g1Call{"ToolSearch", "{\"query\":\"get_task\",\"type\":\"mcp\"}"})
			if slices.Contains(f.last, "panel__get_task") != (mode == "node") {
				t.Error("wrong automatic selection", f.last)
			}
			bodies, _ := f.run(t, nil, "panel", search(read), g1Call{read, readArgs})
			if !strings.Contains(bodies[2], want) {
				t.Error("missing native projection")
			}
			args := fmt.Sprintf("{\"projectId\":%q,\"taskId\":%q}", project, task)
			bodies, _ = f.run(t, nil, "panel", explicit("get_task"), g1Call{"panel__get_task", args})
			if !strings.Contains(bodies[2], want) {
				t.Error("explicit service failed")
			}
			bodies, cards := f.run(t, nil, "deny", g1Call{"CollabContext", "{}"}, search(comment), g1Call{comment, commentArgs}, explicit("comment_task"), g1Call{"panel__comment_task", strings.TrimSuffix(args, "}") + ",\"body\":\"denied\"}"})
			if cards != 1 || !strings.Contains(bodies[5], "SCOPE_DENIED") || posts.Load() != 0 {
				t.Errorf("alternate route after denial cards=%d http=%d", cards, posts.Load())
			}
			beforeCLI := processes(t)
			if beforeCLI != baseline {
				t.Fatal("unexpected child process during native/MCP or denial")
			}
			for i := range 2 {
				if i == 1 {
					t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-record.json")
					if paneltools.Enabled() {
						t.Fatal("gate remained active")
					}
				}
				p := exec.CommandContext(t.Context(), "node", cli...)
				p.Env = []string{"ALMA_API_URL=" + srv.URL, "ALMA_THREAD_ID=bound", "ALMA_COLLAB_PROOF=" + collabcaller.Proof("bound")}
				out, err := p.Output()
				if err != nil || !strings.Contains(string(out), want) {
					t.Fatal("CLI failed", err)
				}
			}
			if posts.Load() != 2 {
				t.Fatal("bad request count")
			}
			children := processes(t) - beforeCLI
			if children != 2 {
				t.Fatalf("CLI child count=%d", children)
			}
			t.Logf("C39 Windows job native/MCP/denied children=%d HTTP=0 authorized CLI children=%d HTTP=%d", beforeCLI-baseline, children, posts.Load())
		})
	}
}
