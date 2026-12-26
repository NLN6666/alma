package api

import (
	"context"
	"net/http"
)

func (c *Client) CollabLocalModelsOnly(ctx context.Context) bool {
	var result struct{ LocalOnly bool }
	return c.do(ctx, http.MethodGet, "/api/collab/model-policy", nil, &result) == nil && result.LocalOnly
}

type CodeQuery struct {
	Host       string `json:"host"`
	Repo       string `json:"repo"`
	Repository string `json:"repository"`
	User       string `json:"user,omitempty"`
	Account    string `json:"account,omitempty"`
	Kind       string `json:"kind"`
	Number     string `json:"number,omitempty"`
	Page       int    `json:"page,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Head       string `json:"head,omitempty"`
	Base       string `json:"base,omitempty"`
}

type CodeRow struct{ Label, Note, Kind, Number, Ref string }
type CodePage struct {
	User, Account, At, Error, CI, Head, Base, Text string
	Provider, Host, Repo, Repository               string
	Rows                                           []CodeRow
	More, Empty                                    bool
}

func (c *Client) ReadGitHub(ctx context.Context, q CodeQuery) (CodePage, error) {
	var result CodePage
	err := c.do(ctx, http.MethodPost, "/api/collab/github/read", q, &result)
	return result, err
}

func (c *Client) ReadCode(ctx context.Context, q CodeQuery) (CodePage, error) {
	var result CodePage
	err := c.do(ctx, http.MethodPost, "/api/collab/gitea/read", q, &result)
	return result, err
}
