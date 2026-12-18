package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Issue is one issue a push created.
type Issue struct {
	Number int    `json:"number"`
	ID     int64  `json:"id"`
	URL    string `json:"html_url"`
}

// CreateIssue opens an issue in repo with labels and assignees.
func (c *Client) CreateIssue(ctx context.Context, repo, title, body string, assignees, labels []string) (Issue, error) {
	in := map[string]any{"title": title, "body": body}
	if len(assignees) > 0 {
		in["assignees"] = assignees
	}
	if len(labels) > 0 {
		in["labels"] = labels
	}
	var out Issue
	err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues", repo), in, &out)
	return out, err
}

// AddSubIssue makes the issue with ID child a sub-issue of issue parent in repo. The child is
// named by its ID, not its number, because it may live in another repo.
func (c *Client) AddSubIssue(ctx context.Context, repo string, parent int, child int64) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/sub_issues", repo, parent),
		map[string]any{"sub_issue_id": child}, nil)
}

// AddBlockedBy records that issue blocked in repo is blocked by the issue with ID blocker.
func (c *Client) AddBlockedBy(ctx context.Context, repo string, blocked int, blocker int64) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by", repo, blocked),
		map[string]any{"issue_id": blocker}, nil)
}

// Assignee is one account an issue in a repo can be assigned to. A Bot is an agent, such as
// the Copilot coding agent.
type Assignee struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Type  string `json:"type"`
}

// Assignees lists the accounts an issue in repo can be assigned to.
func (c *Client) Assignees(ctx context.Context, repo string) ([]Assignee, error) {
	var all []Assignee
	for page := 1; page <= 10; page++ {
		var out []Assignee
		q := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/assignees?%s", repo, q.Encode()), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < 100 {
			break
		}
	}
	return all, nil
}

// IssueState is an issue as a breakdown reads it back.
type IssueState struct {
	Number      int    `json:"number"`
	ID          int64  `json:"id"`
	URL         string `json:"html_url"`
	Body        string `json:"body"`
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []Assignee `json:"assignees"`
	// PullRequest is set when the issue is a pull request, which a breakdown never made.
	PullRequest *struct{} `json:"pull_request,omitempty"`
}

// HasLabel reports whether the issue carries the label name.
func (s IssueState) HasLabel(name string) bool {
	for _, l := range s.Labels {
		if l.Name == name {
			return true
		}
	}
	return false
}

// GetIssue reads one issue.
func (c *Client) GetIssue(ctx context.Context, repo string, number int) (IssueState, error) {
	var out IssueState
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d", repo, number), nil, &out)
	return out, err
}

// IssuesSince lists the issues of repo updated at or after since, newest first, up to 1,000.
func (c *Client) IssuesSince(ctx context.Context, repo string, since time.Time) ([]IssueState, error) {
	var all []IssueState
	for page := 1; page <= 10; page++ {
		var out []IssueState
		q := url.Values{"state": {"all"}, "since": {since.UTC().Format(time.RFC3339)}, "per_page": {"100"},
			"page": {fmt.Sprint(page)}, "sort": {"created"}, "direction": {"desc"}}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues?%s", repo, q.Encode()), nil, &out); err != nil {
			return nil, err
		}
		for _, is := range out {
			if is.PullRequest == nil {
				all = append(all, is)
			}
		}
		if len(out) < 100 {
			break
		}
	}
	return all, nil
}

// UpdateIssue changes the fields of one issue, such as body, state and state_reason.
func (c *Client) UpdateIssue(ctx context.Context, repo string, number int, fields map[string]any) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repo, number), fields, nil)
}

// AddLabels adds labels to one issue. A label that does not exist is created by GitHub.
func (c *Client) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number),
		map[string]any{"labels": labels}, nil)
}

// AddAssignees adds assignees to one issue.
func (c *Client) AddAssignees(ctx context.Context, repo string, number int, logins []string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/assignees", repo, number),
		map[string]any{"assignees": logins}, nil)
}

// Labels lists the labels of repo.
func (c *Client) Labels(ctx context.Context, repo string) ([]string, error) {
	var all []string
	for page := 1; page <= 10; page++ {
		var out []struct {
			Name string `json:"name"`
		}
		q := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/labels?%s", repo, q.Encode()), nil, &out); err != nil {
			return nil, err
		}
		for _, l := range out {
			all = append(all, l.Name)
		}
		if len(out) < 100 {
			break
		}
	}
	return all, nil
}

// BlockedBy lists the issues that block issue number in repo.
func (c *Client) BlockedBy(ctx context.Context, repo string, number int) ([]IssueState, error) {
	var out []IssueState
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by?per_page=100", repo, number), nil, &out)
	return out, err
}

// RemoveBlockedBy deletes the relation that the issue with ID blocker blocks issue number.
func (c *Client) RemoveBlockedBy(ctx context.Context, repo string, number int, blocker int64) error {
	err := c.do(ctx, http.MethodDelete, fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by/%d", repo, number, blocker), nil, nil)
	var he *Error
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		return nil
	}
	return err
}
