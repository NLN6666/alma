package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func TestAdvisorEvidenceTarget(t *testing.T) {
	const host = "https://gitea.invalid:3443/team/"
	for _, tc := range []struct {
		name   string
		change func(*linkIdentity, *collab.ProjectTaskDetail, *collab.ProjectSnapshot)
	}{
		{name: "verified current submission"},
		{"ambiguous", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.CurrentPullRequests = append(d.CurrentPullRequests, d.CurrentPullRequests[0])
		}},
		{"manual", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.CurrentPullRequests[0].Verified = false
		}},
		{"unbound", func(i *linkIdentity, _ *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) { i.Binding = "" }},
		{"foreign URL", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.CurrentPullRequests[0].Url = host + "other/repo/pulls/7"
		}},
		{"wrong PR sync", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.Gitea.Pulls[0].Number = 8
		}},
		{"stale completion", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.Task.CompletionStale = true
		}},
		{"access limited", func(_ *linkIdentity, d *collab.ProjectTaskDetail, _ *collab.ProjectSnapshot) {
			d.Task.AccessLimited = true
		}},
		{"permission changed between reads", func(_ *linkIdentity, _ *collab.ProjectTaskDetail, s *collab.ProjectSnapshot) {
			s.Nodes[0].AccessLimited = true
		}},
		{"duplicate snapshot task", func(_ *linkIdentity, _ *collab.ProjectTaskDetail, s *collab.ProjectSnapshot) {
			s.Nodes = append(s.Nodes, s.Nodes[0])
			s.Nodes[0].AccessLimited = true
			s.Nodes[1].Version++
		}},
		{"archived project", func(_ *linkIdentity, _ *collab.ProjectTaskDetail, s *collab.ProjectSnapshot) {
			date := "2026-01-02"
			s.ArchivedAt = &date
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			submission, state, head := "11111111-1111-4111-8111-111111111111", "open", strings.Repeat("a", 40)
			id := linkIdentity{Task: "task", Binding: "22222222-2222-4222-8222-222222222222", Repository: "42", URL: host + "org/repo/"}
			detail := collab.ProjectTaskDetail{
				Task:                collab.ProjectTaskView{ID: id.Task},
				CurrentSubmissionID: &submission,
				CurrentPullRequests: []collab.SubmittedPullRequestView{
					{Provider: "gitea.invalid:3443", Repo: "org/repo", PrNumber: 7, Url: id.URL + "pulls/7", Source: "gitea", Verified: true},
				},
				Gitea: &collab.TaskGiteaView{Pulls: []collab.GiteaTaskPullView{{Number: 7, State: &state, HeadSha: &head}}},
			}
			snapshot := collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{Nodes: []collab.ProjectTaskView{detail.Task}}}
			if tc.change != nil {
				tc.change(&id, &detail, &snapshot)
			}
			target, ok := advisorPull(host, id, detail, snapshot)
			if tc.change != nil {
				if ok {
					t.Fatal("unsafe review target admitted")
				}
				return
			}
			if !ok || target.host != strings.TrimSuffix(host, "/") || target.repo != "org/repo" || target.number != "7" || target.head != head {
				t.Fatal("verified current submission did not resolve to its pinned PR")
			}
		})
	}
}

func TestAdvisorEvidenceBoundedPatch(t *testing.T) {
	diff := strings.Repeat("有效🚀<>\\\"\u2028\t\n\x00", 5000)
	evidence := advisorEvidence{
		Project: "project", Task: "task", Version: "2", Repo: "https://gitea.invalid/org/repo", PR: "7",
		Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), CI: "failure", Diff: diff,
	}
	text, err := encodeAdvisorEvidence(evidence)
	if err != nil || len(text) > advisorEvidenceLimit || len(text) < advisorEvidenceLimit-7 || !utf8.ValidString(text) {
		t.Fatalf("invalid evidence size or encoding: bytes=%d err=%v", len(text), err)
	}
	var parsed advisorEvidence
	if err := json.Unmarshal([]byte(text), &parsed); err != nil || !parsed.DiffTruncated || parsed.Diff == "" ||
		!strings.HasPrefix(diff, parsed.Diff) || parsed.Task != evidence.Task || parsed.Head != evidence.Head || parsed.CI != evidence.CI {
		t.Fatal("bounded evidence lost its target or damaged the retained patch")
	}
	if again, err := encodeAdvisorEvidence(evidence); err != nil || again != text {
		t.Fatal("same evidence cannot be rechecked by byte equality")
	}
	// A change outside the excerpt must still invalidate the ticket.
	evidence.Diff += "different tail"
	if changed, err := encodeAdvisorEvidence(evidence); err != nil || changed == text {
		t.Fatal("different provider diff produced the same evidence")
	}
}

func TestAdvisorEvidenceLiveRead(t *testing.T) {
	target := advisorPullTarget{"https://gitea.invalid/team", "org/repo", "42", "7", strings.Repeat("a", 40), "open"}
	for _, name := range []string{"public", "private", "unknown privacy", "changed head", "foreign repo", "foreign account"} {
		t.Run(name, func(t *testing.T) {
			var bundleReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Error("unexpected method")
				}
				switch r.URL.Path {
				case "/api/collab/gitea/read":
					var q api.CodeQuery
					if json.NewDecoder(r.Body).Decode(&q) != nil || q.Kind != "identity" || q.User != "alice" ||
						q.Account != "" || q.Repository != target.repository || q.Repo != target.repo || q.Host != target.host {
						t.Error("identity request not anchored to the linked account and repository")
					}
					user := "alice"
					if name == "foreign account" {
						user = "mallory"
					}
					_ = json.NewEncoder(w).Encode(api.CodePage{Provider: "gitea", Host: target.host, User: user, Account: "100"})
				case "/api/collab/gitea/inspect":
					bundleReads.Add(1)
					var q api.GiteaInspectQuery
					if json.NewDecoder(r.Body).Decode(&q) != nil || q.Op != "pr_bundle" || q.Head != target.head || q.Number != target.number ||
						q.Repo != target.repo || q.Repository != target.repository || q.Host != target.host || q.User != "alice" || q.Account != "100" {
						t.Error("PR request not pinned to the validated target")
					}
					private := name == "private"
					res := api.GiteaInspectResponse{
						Provider: "gitea", Host: target.host, Repo: target.repo, Repository: target.repository, User: "alice", Account: "100",
						RepositoryPrivate: &private,
						PullBundle: &api.GiteaPullBundle{
							PR:   api.GiteaPullDetailSummary{Number: "7", Head: target.head, Base: strings.Repeat("b", 40), State: "open", CIState: "failure"},
							Diff: "+PR code\n",
						},
					}
					switch name {
					case "unknown privacy":
						res.RepositoryPrivate = nil
					case "changed head":
						res.PullBundle.PR.Head = strings.Repeat("c", 40)
					case "foreign repo":
						res.Repository = "43"
					}
					_ = json.NewEncoder(w).Encode(res)
				default:
					t.Error("unexpected endpoint")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			bundle, _, err := advisorReviewBundle(t.Context(), api.NewClient(srv.URL), target, "alice")
			if name == "public" {
				if err != nil || bundle == nil || bundle.PR.CIState != "failure" || bundle.Diff != "+PR code\n" {
					t.Fatal("validated live PR patch and CI were not accepted")
				}
				return
			}
			if err != errAdvisorEvidence || bundle != nil {
				t.Fatal("unverified provider data escaped")
			}
			if name == "foreign account" && bundleReads.Load() != 0 {
				t.Fatal("read PR after account mismatch")
			}
		})
	}
}
