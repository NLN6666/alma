package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

const advisorEvidenceLimit = 65536

var errAdvisorEvidence = errors.New("Advisor could not verify review evidence")

type advisorPullTarget struct {
	host, repo, repository, number, head, state string
}

type advisorEvidence struct {
	Project       string `json:"project"`
	Task          string `json:"task"`
	Version       string `json:"version"`
	Scope         string `json:"scope"`
	Repo          string `json:"repo"`
	PR            string `json:"pr"`
	Head          string `json:"head"`
	Base          string `json:"base"`
	State         string `json:"state"`
	CI            string `json:"ci"`
	Diff          string `json:"diff"`
	DiffTruncated bool   `json:"diffTruncated"`
	DiffDigest    string `json:"diffDigest"`
}

// Resolve anew on each call. The desktop ticket compares the same evidence
// bytes before and after inference; neither snapshots nor authorization are cached here.
func (g *panelGrant) productionEvidence(ctx context.Context, id linkIdentity) (string, error) {
	if g.off || g.edge.Task == "" || g.client == nil || g.service == nil || !g.service.HasSession() ||
		os.Getenv("ALMA_DISABLE_GITEA_REVIEW") == "1" {
		return "", errAdvisorEvidence
	}
	detail, snapshot, err := g.boundProjection(ctx, id, nil)
	if err != nil {
		return "", errAdvisorEvidence
	}
	target, ok := advisorPull(g.gitea, id, detail, snapshot)
	if !ok {
		return "", errAdvisorEvidence
	}

	// The linked conversation's read permission is not an export grant. The
	// independently chosen model can be remote: require explicit public scope.
	var scope learningSnapshot
	req := learningRequest{Op: "scope", User: id.User, Task: id.Task, Version: id.Version}
	if err := g.service.PostProjectJSON(ctx, id.Project, "learning", req, func(body io.Reader) error {
		return decodeLearningPages(body, &scope)
	}); err != nil || !scope.matches(id) || scope.Policy.Level != "public" || scope.Policy.LocalOnly {
		return "", errAdvisorEvidence
	}
	linked, err := g.service.GiteaAccount(ctx)
	if err != nil || !linked.Linked || linked.UserName == nil || *linked.UserName == "" {
		return "", errAdvisorEvidence
	}
	bundle, account, err := advisorReviewBundle(ctx, g.client, target, *linked.UserName)
	if err != nil || ctx.Err() != nil {
		return "", errAdvisorEvidence
	}
	permission := snapshot.PermissionVersion
	return encodeAdvisorEvidence(advisorEvidence{
		Project: id.Project, Task: id.Task, Version: id.Version,
		Scope: linkDigest(id.User, id.Binding, id.Repository, *detail.CurrentSubmissionID, account, strconv.Itoa(scope.Policy.Revision),
			strconv.FormatInt(int64(permission.Global), 10), strconv.FormatInt(int64(permission.Project), 10)),
		Repo: target.host + "/" + target.repo, PR: target.number, Head: bundle.PR.Head, Base: bundle.PR.Base,
		State: target.state, CI: bundle.PR.CIState, Diff: bundle.Diff, DiffTruncated: bundle.DiffTruncated,
	})
}

func advisorPull(instance string, id linkIdentity, detail collab.ProjectTaskDetail, snapshot collab.ProjectSnapshot) (advisorPullTarget, bool) {
	denied := advisorPullTarget{}
	if id.Archived || !advisorExportableTask(detail.Task) || !advisorExportableSnapshot(snapshot, id.Task, detail.Task.Version) ||
		detail.CurrentSubmissionID == nil || !validLinkID.MatchString(*detail.CurrentSubmissionID) ||
		!validLinkID.MatchString(id.Binding) || !linkNumber(id.Repository) || id.Repository == "0" ||
		len(detail.CurrentPullRequests) != 1 || detail.Gitea == nil || len(detail.Gitea.Pulls) != 1 {
		return denied, false
	}
	base, err := url.Parse(instance)
	if err != nil || base.Scheme != "https" || collabBase(instance) != instance || !id.onGitea(instance) {
		return denied, false
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(id.URL, instance), "/")
	ref := detail.CurrentPullRequests[0]
	number := strconv.FormatInt(int64(ref.PrNumber), 10)
	if loc, ok := codeTarget(instance, id.URL, ref.Url); !ok || loc.kind != "pull" || loc.number != number ||
		ref.Url != id.URL+"pulls/"+number || !ref.Verified || ref.Source != "gitea" ||
		(ref.Provider != "gitea" && ref.Provider != base.Host) || !strings.EqualFold(ref.Repo, repo) {
		return denied, false
	}
	if primary := detail.CurrentPullRequest; primary != nil && *primary != ref {
		return denied, false
	}
	if expected := detail.GiteaRepositoryURL; expected != nil && *expected != id.URL {
		return denied, false
	}
	if expected := detail.Gitea.RepositoryURL; expected != nil && *expected != id.URL {
		return denied, false
	}
	if expected := detail.Gitea.Repository; expected != nil && !strings.EqualFold(*expected, repo) {
		return denied, false
	}
	pull := detail.Gitea.Pulls[0]
	if pull.Number != ref.PrNumber || pull.State == nil || pull.HeadSha == nil || (pull.Error != nil && *pull.Error != "") ||
		!advisorValidSHA(*pull.HeadSha) {
		return denied, false
	}
	switch *pull.State {
	case "open", "draft", "closed", "merged":
		return advisorPullTarget{strings.TrimSuffix(instance, "/"), repo, id.Repository, number, *pull.HeadSha, *pull.State}, true
	default:
		return denied, false
	}
}

func advisorExportableTask(task collab.ProjectTaskView) bool {
	return task.ArchivedAt == nil && !task.AccessLimited && !task.CompletionStale
}

func advisorExportableSnapshot(snapshot collab.ProjectSnapshot, id string, version collab.Int64) bool {
	if snapshot.ArchivedAt != nil {
		return false
	}
	found := false
	for _, task := range snapshot.Nodes {
		if task.ID != id {
			continue
		}
		if found || task.Version != version || !advisorExportableTask(task) {
			return false
		}
		found = true
	}
	return found
}

func advisorValidSHA(sha string) bool { return codeCommit.MatchString("commit/" + sha) }

func advisorReviewBundle(ctx context.Context, client *api.Client, target advisorPullTarget, username string) (*api.GiteaPullBundle, string, error) {
	identity, err := client.ReadCode(ctx, api.CodeQuery{
		Kind: "identity", Host: target.host, Repo: target.repo, Repository: target.repository, User: username,
	})
	if err != nil || identity.Error != "" || identity.Provider != "gitea" || identity.Host != target.host ||
		!strings.EqualFold(identity.User, username) || !linkNumber(identity.Account) || identity.Account == "0" {
		return nil, "", errAdvisorEvidence
	}
	res, err := client.InspectGitea(ctx, api.GiteaInspectQuery{
		Op: "pr_bundle", Host: target.host, Repo: target.repo, Repository: target.repository,
		User: identity.User, Account: identity.Account, Number: target.number, Head: target.head,
	})
	bundle := res.PullBundle
	if err != nil || res.Error != "" || res.FeatureDisabled || res.Provider != "gitea" || res.Host != target.host ||
		res.Repo != target.repo || res.Repository != target.repository || res.User != identity.User ||
		res.Account != identity.Account || res.RepositoryPrivate == nil || *res.RepositoryPrivate || bundle == nil {
		return nil, "", errAdvisorEvidence
	}
	pr := bundle.PR
	state := pr.State
	if pr.Merged {
		state = "merged"
	} else if pr.Draft && state == "open" {
		state = "draft"
	}
	if pr.Number != target.number || pr.Head != target.head || !advisorValidSHA(pr.Base) || state != target.state ||
		bundle.Diff == "" || pr.CIState == "" || pr.CIState == "denied" {
		return nil, "", errAdvisorEvidence
	}
	return bundle, identity.Account, nil
}

func encodeAdvisorEvidence(e advisorEvidence) (string, error) {
	diff := e.Diff
	if !utf8.ValidString(diff) {
		return "", errAdvisorEvidence
	}
	e.Diff = ""
	// Even if different trailing bytes are outside the excerpt, the ticket
	// should detect a change anywhere in the diff returned by the provider.
	e.DiffDigest = linkDigest(diff)
	sourceTruncated := e.DiffTruncated
	e.DiffTruncated = false
	raw, err := json.Marshal(e)
	if err != nil || len(raw) >= advisorEvidenceLimit {
		return "", errAdvisorEvidence
	}
	end := advisorDiffPrefix(diff, advisorEvidenceLimit-len(raw))
	e.Diff, e.DiffTruncated = diff[:end], sourceTruncated || end < len(diff)
	raw, err = json.Marshal(e)
	if err != nil {
		return "", errAdvisorEvidence
	}
	return string(raw), nil
}

// Count the encoded bytes so escape-heavy patches cannot exceed the cap and
// truncation never splits a UTF-8 rune or a JSON escape.
func advisorDiffPrefix(diff string, budget int) int {
	for i, r := range diff {
		n := utf8.RuneLen(r)
		switch r {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n = 2
		case '<', '>', '&', '\u2028', '\u2029':
			n = 6
		default:
			if r < ' ' {
				n = 6
			}
		}
		if budget < n {
			return i
		}
		budget -= n
	}
	return len(diff)
}
