package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type workRemote struct{ Host, Repo, ID, User, Account, Branch, Head, Base, BaseSHA, RemoteSHA string }
type workPull struct {
	Number     json.Number
	Title      string
	Head, Base struct {
		Ref, SHA string
		Repo     struct{ ID json.Number }
	}
}

var errWorkRemote = errors.New("无法确认 gt 账号、仓库或分支。请检查登录、权限和网络。")
var errWorkUnknown = errors.New("结果未知。请先核实远端记录，切勿重复操作。")
var workBranchName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._/-]*$`)
var writingWork sync.Map

func (r workRemote) request(ctx context.Context, path string, body any, out any) error {
	args := []string{"api", "--host", r.Host, "--user", r.User, "--no-input"}
	var raw []byte
	if body == nil {
		args = append(args, "-X", "GET")
	} else {
		raw, _ = json.Marshal(body)
		args = append(args, "-X", "POST", "--input", "-")
	}
	text, err := workRun(ctx, "", raw, "gt", append(args, "repos/"+r.Repo+path)...)
	if err != nil || json.Unmarshal([]byte(text), out) != nil {
		return errWorkRemote
	}
	return nil
}
func (r workRemote) verify(ctx context.Context, dir, remote string) (workRemote, error) {
	if !workBranchName.MatchString(r.Branch) || strings.Contains(r.Branch, "..") || strings.HasPrefix(remote, "-") || remote == "" {
		return r, errWorkRemote
	}
	raw, err := workRun(ctx, dir, nil, "git", "remote", "get-url", "--push", "--all", remote)
	if err != nil || collabBase(strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git")) != r.Host+"/"+r.Repo+"/" {
		return r, errWorkRemote
	}
	var me struct {
		ID    json.Number
		Login string
	}
	user, err := workRun(ctx, "", nil, "gt", "api", "--host", r.Host, "--user", r.User, "--no-input", "-X", "GET", "user")
	if err != nil || json.Unmarshal([]byte(user), &me) != nil || me.ID.String() != r.Account || me.Login != r.User {
		return r, errWorkRemote
	}
	var repo struct {
		ID       json.Number
		FullName string `json:"full_name"`
		Default  string `json:"default_branch"`
		HTML     string `json:"html_url"`
	}
	if r.request(ctx, "", nil, &repo) != nil || repo.ID.String() != r.ID || repo.FullName != r.Repo || repo.HTML != r.Host+"/"+r.Repo {
		return r, errWorkRemote
	}
	if r.Base == "" {
		r.Base = repo.Default
	}
	if !workBranchName.MatchString(r.Base) || strings.Contains(r.Base, "..") {
		return r, errWorkRemote
	}
	var base struct{ Commit struct{ ID string } }
	if r.request(ctx, "/branches/"+url.PathEscape(r.Base), nil, &base) != nil || base.Commit.ID == "" {
		return r, errWorkRemote
	}
	r.BaseSHA = base.Commit.ID
	r.RemoteSHA = ""
	data, e := r.git(ctx, dir, "ls-remote", "--heads", r.Host+"/"+r.Repo+".git", "refs/heads/"+r.Branch)
	if e != nil {
		return r, errWorkRemote
	}
	if data != "" {
		sha, ref, ok := strings.Cut(data, "\t")
		if !ok || ref != "refs/heads/"+r.Branch {
			return r, errWorkRemote
		}
		r.RemoteSHA = sha
	}
	return r, nil
}
func (r workRemote) git(ctx context.Context, dir string, args ...string) (string, error) {
	// Git invokes credential helpers through a shell. Only a fixed command and
	// an allow-listed login are interpolated, never a token, remote or branch.
	if !workLogin.MatchString(r.User) {
		return "", errWorkRemote
	}
	helper := "gt"
	if gt := bundledGT(); gt != "" {
		helper = "'" + strings.ReplaceAll(filepath.ToSlash(gt), "'", `'\''`) + "'"
	}
	opts := []string{"-c", "credential.helper=", "-c", "credential.helper=!" + helper + " auth git-credential --user " + r.User + " --no-input", "-c", "credential.useHttpPath=true", "-c", "http.followRedirects=false", "-c", "http.extraHeader=", "-c", "credential.username=" + r.User}
	return workRun(ctx, dir, nil, "git", append(opts, args...)...)
}

var workLogin = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)

func (r workRemote) find(ctx context.Context) (workPull, error) {
	for n := 1; n <= 100; n++ {
		var rows []workPull
		if r.request(ctx, "/pulls?state=all&limit=30&page="+itoa(n), nil, &rows) != nil {
			return workPull{}, errWorkRemote
		}
		for _, p := range rows {
			if p.Head.Ref == r.Branch && p.Base.Ref == r.Base && p.Head.Repo.ID.String() == r.ID && p.Base.Repo.ID.String() == r.ID && p.Head.SHA == r.Head {
				return p, nil
			}
		}
		if len(rows) < 30 {
			return workPull{}, nil
		}
	}
	return workPull{}, errWorkRemote
}
func (r workRemote) writeKey(op string) string {
	return "alma.work." + linkDigest(op, r.Host, r.ID, r.Branch, r.Base, r.Head)
}

// Only an attempted write can be ambiguous. Preflight failures leave no
// durable marker; an inconclusive read must not release an earlier marker.
func (r workRemote) beginWrite(ctx context.Context, op string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := r.writeKey(op)
	if v, _ := cvLocalGet(key); v == "unknown" {
		return errWorkUnknown
	}
	cvLocalSet(key, "unknown")
	LocalFlush()
	return nil
}

func (r workRemote) reconcile(number string) {
	if r.Head == "" || r.RemoteSHA != r.Head {
		return
	}
	cvLocalDel(r.writeKey("push"))
	if number != "" {
		cvLocalDel(r.writeKey("create"))
	}
	LocalFlush()
}

func (r workRemote) publish(ctx context.Context, dir, remote, op, title, body string) (workPull, error) {
	if r.Branch == r.Base || r.Head == r.BaseSHA {
		return workPull{}, errors.New("请选择包含新提交的开发分支。")
	}
	if op == "push" {
		if r.RemoteSHA == r.Head {
			return workPull{}, nil
		}
		if err := r.beginWrite(ctx, op); err != nil {
			return workPull{}, err
		}
		_, _ = r.git(ctx, dir, "push", "--no-follow-tags", "--recurse-submodules=no", r.Host+"/"+r.Repo+".git", r.Head+":refs/heads/"+r.Branch)
		current, e := r.verify(ctx, dir, remote)
		if e != nil || current.RemoteSHA != r.Head {
			return workPull{}, errWorkUnknown
		}
		return workPull{}, nil
	}
	if op != "create" || strings.TrimSpace(title) == "" || r.RemoteSHA != r.Head {
		return workPull{}, errWorkRemote
	}
	p, err := r.find(ctx)
	if err != nil || p.Number != "" {
		return p, err
	}
	if err := r.beginWrite(ctx, op); err != nil {
		return workPull{}, err
	}
	var reply workPull
	// Even on a timeout, settle from the authoritative branch pair and head.
	_ = r.request(ctx, "/pulls", map[string]string{"head": r.Branch, "base": r.Base, "title": title, "body": body}, &reply)
	p, err = r.find(ctx)
	if err != nil || p.Number == "" {
		return workPull{}, errWorkUnknown
	}
	return p, nil
}
