package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/turns"
)

func TestAdvisorEnteredHumanInput(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"human", `{"userMessage":{"role":"user","parts":[{"type":"text","text":"Current"},{"type":"reasoning","text":"Private"},{"type":"file","url":"local"},{"type":"text","text":"question"}]}}`, "Current\nquestion"},
		{"room null", `{"source":"bot-room","botId":"bot1","roomThreadId":"room1","userMessage":null,"advisorQuestion":"New human question","ephemeralContext":"UNRELATED ROOM HISTORY"}`, "New human question"},
		{"room automated", `{"source":"bot-room","botId":"bot1","roomThreadId":"room1","userMessage":{"role":"user","parts":[{"type":"text","text":"Bot-generated next step"}]}}`, ""},
		{"room unidentified", `{"source":"bot-room","userMessage":null,"advisorQuestion":"Not bound to a room"}`, ""},
		{"linked task", `{"ephemeralContext":"[协同面板 · 当前对话关联的任务节点] task evidence","userMessage":{"role":"user","parts":[{"type":"text","text":"Review the PR"}]}}`, ""},
		{"automated", `{"source":"cron","userMessage":{"role":"user","parts":[{"type":"text","text":"Scheduled reminder"}]}}`, ""},
		{"Herdr", `{"source":"herdr","userMessage":{"role":"user","parts":[{"type":"text","text":"External turn"}]}}`, ""},
		{"regenerate", `{"regenerate":true,"userMessage":null}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var entered enteredSends
			entered.note("t", []byte(`{"type":"generate_response","data":`+c.body+`}`), true)
			send, _ := entered.take("t")
			var got string
			if input := send.Facts.AdvisorInput; input != nil {
				got = input.Question
			}
			if got != c.want {
				t.Fatalf("captured %q, want %q", got, c.want)
			}
		})
	}
}

func TestAdvisorToolBridgeAuthentication(t *testing.T) {
	s := &Server{Secret: "test-bridge-secret", turns: turns.New(nil, nil, nil)}
	for _, c := range []struct {
		secret string
		status int
	}{{"", http.StatusNotFound}, {"wrong", http.StatusNotFound}, {s.Secret, http.StatusForbidden}} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:23001"+turns.AdvisorToolPath, strings.NewReader(`{"session":"missing"}`))
		req.Header.Set(nodebridge.SecretHeader, c.secret)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != c.status {
			t.Fatalf("private endpoint returned %d, want %d", w.Code, c.status)
		}
	}
}
