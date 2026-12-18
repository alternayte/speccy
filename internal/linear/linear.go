// Package linear is the client of Linear's GraphQL API that a breakdown push and a Linear site
// use (docs/specs/breakdown-overhaul.md). It sends fixed queries against the published schema:
// no tool shape is guessed.
package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Endpoint is Linear's GraphQL endpoint.
const Endpoint = "https://api.linear.app/graphql"

// BatchSize is the most issues one issueBatchCreate takes.
const BatchSize = 50

// ErrUnauthorized is a key Linear refuses.
var ErrUnauthorized = errors.New("the Linear API refused the key")

// Client calls the API with one personal API key.
type Client struct {
	key  string
	url  string
	http *http.Client
}

// New returns a client for key. url is the endpoint; empty is Linear's.
func New(key, url string) *Client {
	if url == "" {
		url = Endpoint
	}
	return &Client{key: strings.TrimSpace(key), url: url, http: &http.Client{Timeout: 60 * time.Second}}
}

// Error is a GraphQL error Linear answered.
type Error struct {
	Message string
	Code    string
}

func (e *Error) Error() string { return e.Message }

// do runs one query. A personal API key goes in the Authorization header with no Bearer prefix.
func (c *Client) do(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach Linear: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code             string `json:"code"`
				UserPresentable  string `json:"userPresentableMessage"`
				UserErrorMessage string `json:"userError"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("the Linear API answered %d with no JSON", res.StatusCode)
	}
	if len(env.Errors) > 0 {
		e := env.Errors[0]
		code := e.Extensions.Code
		if code == "AUTHENTICATION_ERROR" {
			return ErrUnauthorized
		}
		msg := e.Message
		if e.Extensions.UserPresentable != "" {
			msg = e.Extensions.UserPresentable
		}
		if code == "RATELIMITED" {
			msg = "Linear's rate limit for this API key is spent. Try again in an hour"
		}
		return &Error{Message: strings.TrimSuffix(msg, "."), Code: code}
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("the Linear API answered %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// Org is the Linear workspace a key belongs to.
type Org struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	URLKey string `json:"urlKey"`
}

// Viewer is the owner of a key and its workspace.
func (c *Client) Viewer(ctx context.Context) (User, Org, error) {
	var out struct {
		Viewer       User `json:"viewer"`
		Organization Org  `json:"organization"`
	}
	err := c.do(ctx, `query { viewer { id name displayName email app active } organization { id name urlKey } }`, nil, &out)
	return out.Viewer, out.Organization, err
}

// Team is one Linear team.
type Team struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

// Teams lists the teams the key can read, by name.
func (c *Client) Teams(ctx context.Context) ([]Team, error) {
	var all []Team
	after := ""
	for {
		var out struct {
			Teams struct {
				Nodes    []Team   `json:"nodes"`
				PageInfo pageInfo `json:"pageInfo"`
			} `json:"teams"`
		}
		vars := map[string]any{"after": nilIfEmpty(after)}
		if err := c.do(ctx, `query($after: String) { teams(first: 100, after: $after) { nodes { id key name } pageInfo { hasNextPage endCursor } } }`, vars, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Teams.Nodes...)
		if !out.Teams.PageInfo.HasNextPage {
			break
		}
		after = out.Teams.PageInfo.EndCursor
	}
	sort.SliceStable(all, func(i, j int) bool { return strings.ToLower(all[i].Name) < strings.ToLower(all[j].Name) })
	return all, nil
}

// Label is one label an issue can take. Group is the label group it sits in; Single is true
// when that group allows one of its labels per issue. TeamID is empty for a workspace label.
type Label struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	TeamID string `json:"team_id,omitempty"`
	Group  string `json:"group,omitempty"`
	Single bool   `json:"single,omitempty"`
}

// Labels lists every label of the workspace that an issue can take, groups left out.
func (c *Client) Labels(ctx context.Context) ([]Label, error) {
	type node struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		IsGroup bool   `json:"isGroup"`
		Team    *Team  `json:"team"`
		Parent  *struct {
			Name      string  `json:"name"`
			GroupType *string `json:"groupType"`
		} `json:"parent"`
	}
	var all []Label
	after := ""
	for {
		var out struct {
			IssueLabels struct {
				Nodes    []node   `json:"nodes"`
				PageInfo pageInfo `json:"pageInfo"`
			} `json:"issueLabels"`
		}
		vars := map[string]any{"after": nilIfEmpty(after)}
		q := `query($after: String) { issueLabels(first: 250, after: $after) { nodes { id name isGroup team { id } parent { name groupType } } pageInfo { hasNextPage endCursor } } }`
		if err := c.do(ctx, q, vars, &out); err != nil {
			return nil, err
		}
		for _, n := range out.IssueLabels.Nodes {
			if n.IsGroup {
				continue
			}
			l := Label{ID: n.ID, Name: n.Name}
			if n.Team != nil {
				l.TeamID = n.Team.ID
			}
			if n.Parent != nil {
				l.Group = n.Parent.Name
				// A group with no type behaves as single-select.
				l.Single = n.Parent.GroupType == nil || *n.Parent.GroupType == "singleSelect"
			}
			all = append(all, l)
		}
		if !out.IssueLabels.PageInfo.HasNextPage {
			break
		}
		after = out.IssueLabels.PageInfo.EndCursor
	}
	sort.SliceStable(all, func(i, j int) bool { return strings.ToLower(all[i].Name) < strings.ToLower(all[j].Name) })
	return all, nil
}

// ForTeam keeps the labels an issue of team can take: the team's and the workspace's.
func ForTeam(labels []Label, team string) []Label {
	var out []Label
	for _, l := range labels {
		if l.TeamID == "" || l.TeamID == team {
			out = append(out, l)
		}
	}
	return out
}

// CreateLabel creates a workspace label.
func (c *Client) CreateLabel(ctx context.Context, name string) (Label, error) {
	var out struct {
		IssueLabelCreate struct {
			IssueLabel Label `json:"issueLabel"`
		} `json:"issueLabelCreate"`
	}
	err := c.do(ctx, `mutation($name: String!) { issueLabelCreate(input: { name: $name }) { issueLabel { id name } } }`,
		map[string]any{"name": name}, &out)
	return out.IssueLabelCreate.IssueLabel, err
}

// User is a person or an agent app of the workspace.
type User struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	App         bool   `json:"app"`
	Active      bool   `json:"active"`
}

// Users lists the active people and agents of the workspace.
func (c *Client) Users(ctx context.Context) ([]User, error) {
	var all []User
	after := ""
	for {
		var out struct {
			Users struct {
				Nodes    []User   `json:"nodes"`
				PageInfo pageInfo `json:"pageInfo"`
			} `json:"users"`
		}
		vars := map[string]any{"after": nilIfEmpty(after)}
		if err := c.do(ctx, `query($after: String) { users(first: 250, after: $after) { nodes { id name displayName email app active } pageInfo { hasNextPage endCursor } } }`, vars, &out); err != nil {
			return nil, err
		}
		for _, u := range out.Users.Nodes {
			if u.Active {
				all = append(all, u)
			}
		}
		if !out.Users.PageInfo.HasNextPage {
			break
		}
		after = out.Users.PageInfo.EndCursor
	}
	return all, nil
}

// Project is one Linear project.
type Project struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	URL     string   `json:"url"`
	TeamIDs []string `json:"team_ids"`
}

type projectNode struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Teams struct {
		Nodes []Team `json:"nodes"`
	} `json:"teams"`
}

func (n projectNode) project() Project {
	p := Project{ID: n.ID, Name: n.Name, URL: n.URL, TeamIDs: []string{}}
	for _, t := range n.Teams.Nodes {
		p.TeamIDs = append(p.TeamIDs, t.ID)
	}
	return p
}

const projectFields = `id name url teams(first: 50) { nodes { id } }`

// Projects lists the newest open projects, up to 100.
func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	var out struct {
		Projects struct {
			Nodes []projectNode `json:"nodes"`
		} `json:"projects"`
	}
	q := `query { projects(first: 100, orderBy: updatedAt, filter: { status: { type: { nin: ["completed", "canceled"] } } }) { nodes { ` + projectFields + ` } } }`
	if err := c.do(ctx, q, nil, &out); err != nil {
		return nil, err
	}
	ps := make([]Project, 0, len(out.Projects.Nodes))
	for _, n := range out.Projects.Nodes {
		ps = append(ps, n.project())
	}
	return ps, nil
}

// GetProject reads one project. ok is false when it does not exist.
func (c *Client) GetProject(ctx context.Context, id string) (Project, bool, error) {
	var out struct {
		Project *projectNode `json:"project"`
	}
	err := c.do(ctx, `query($id: String!) { project(id: $id) { `+projectFields+` } }`, map[string]any{"id": id}, &out)
	if notFound(err) {
		return Project{}, false, nil
	}
	if err != nil || out.Project == nil {
		return Project{}, false, err
	}
	return out.Project.project(), true, nil
}

// CreateProject creates a project with a client ID, so a retry finds it instead of making a
// second one.
func (c *Client) CreateProject(ctx context.Context, id, name, description string, teamIDs []string) (Project, error) {
	var out struct {
		ProjectCreate struct {
			Project projectNode `json:"project"`
		} `json:"projectCreate"`
	}
	vars := map[string]any{"input": map[string]any{"id": id, "name": name, "description": short(description, 255), "teamIds": teamIDs}}
	err := c.do(ctx, `mutation($input: ProjectCreateInput!) { projectCreate(input: $input) { project { `+projectFields+` } } }`, vars, &out)
	return out.ProjectCreate.Project.project(), err
}

// SetProjectTeams sets the teams of a project, so issues of each team can join it.
func (c *Client) SetProjectTeams(ctx context.Context, id string, teamIDs []string) error {
	vars := map[string]any{"id": id, "input": map[string]any{"teamIds": teamIDs}}
	return c.do(ctx, `mutation($id: String!, $input: ProjectUpdateInput!) { projectUpdate(id: $id, input: $input) { success } }`, vars, nil)
}

// Milestone is one project milestone.
type Milestone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Milestones lists a project's milestones.
func (c *Client) Milestones(ctx context.Context, projectID string) ([]Milestone, error) {
	var out struct {
		Project *struct {
			ProjectMilestones struct {
				Nodes []Milestone `json:"nodes"`
			} `json:"projectMilestones"`
		} `json:"project"`
	}
	err := c.do(ctx, `query($id: String!) { project(id: $id) { projectMilestones(first: 100) { nodes { id name } } } }`, map[string]any{"id": projectID}, &out)
	if err != nil || out.Project == nil {
		return nil, err
	}
	return out.Project.ProjectMilestones.Nodes, nil
}

// CreateMilestone creates a milestone with a client ID.
func (c *Client) CreateMilestone(ctx context.Context, id, projectID, name string, sortOrder float64) (Milestone, error) {
	var out struct {
		ProjectMilestoneCreate struct {
			ProjectMilestone Milestone `json:"projectMilestone"`
		} `json:"projectMilestoneCreate"`
	}
	vars := map[string]any{"input": map[string]any{"id": id, "projectId": projectID, "name": name, "sortOrder": sortOrder}}
	err := c.do(ctx, `mutation($input: ProjectMilestoneCreateInput!) { projectMilestoneCreate(input: $input) { projectMilestone { id name } } }`, vars, &out)
	return out.ProjectMilestoneCreate.ProjectMilestone, err
}

// State is one workflow state of a team.
type State struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Position float64 `json:"position"`
}

// States lists a team's workflow states in board order.
func (c *Client) States(ctx context.Context, teamID string) ([]State, error) {
	var out struct {
		Team *struct {
			States struct {
				Nodes []State `json:"nodes"`
			} `json:"states"`
		} `json:"team"`
	}
	err := c.do(ctx, `query($id: String!) { team(id: $id) { states(first: 100) { nodes { id name type position } } } }`, map[string]any{"id": teamID}, &out)
	if err != nil || out.Team == nil {
		return nil, err
	}
	s := out.Team.States.Nodes
	sort.SliceStable(s, func(i, j int) bool { return s[i].Position < s[j].Position })
	return s, nil
}

// FirstOfType is the first state of a type in board order, such as the first started state.
func FirstOfType(states []State, typ string) (State, bool) {
	for _, s := range states {
		if s.Type == typ {
			return s, true
		}
	}
	return State{}, false
}

// Relation is one blocking relation: Blocker blocks Blocked.
type Relation struct {
	ID      string `json:"id"`
	Blocker string `json:"blocker"`
	Blocked string `json:"blocked"`
}

// Issue is an issue as a breakdown reads it back.
type Issue struct {
	ID         string     `json:"id"`
	Identifier string     `json:"identifier"`
	URL        string     `json:"url"`
	Title      string     `json:"title"`
	TeamID     string     `json:"team_id"`
	State      State      `json:"state"`
	AssigneeID string     `json:"assignee_id"`
	DelegateID string     `json:"delegate_id"`
	LabelIDs   []string   `json:"label_ids"`
	Blocks     []Relation `json:"blocks"`
}

type issueNode struct {
	ID         string `json:"id"`
	Identifier string `json:"identifier"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Team       Team   `json:"team"`
	State      State  `json:"state"`
	Assignee   *User  `json:"assignee"`
	Delegate   *User  `json:"delegate"`
	Labels     struct {
		Nodes []Label `json:"nodes"`
	} `json:"labels"`
	Relations struct {
		Nodes []struct {
			ID           string `json:"id"`
			Type         string `json:"type"`
			RelatedIssue struct {
				ID string `json:"id"`
			} `json:"relatedIssue"`
		} `json:"nodes"`
	} `json:"relations"`
}

const issueFields = `id identifier url title team { id key name } state { id name type position } assignee { id } delegate { id }
labels(first: 50) { nodes { id name } } relations(first: 100) { nodes { id type relatedIssue { id } } }`

func (n issueNode) issue() Issue {
	is := Issue{ID: n.ID, Identifier: n.Identifier, URL: n.URL, Title: n.Title, TeamID: n.Team.ID, State: n.State,
		LabelIDs: []string{}, Blocks: []Relation{}}
	if n.Assignee != nil {
		is.AssigneeID = n.Assignee.ID
	}
	if n.Delegate != nil {
		is.DelegateID = n.Delegate.ID
	}
	for _, l := range n.Labels.Nodes {
		is.LabelIDs = append(is.LabelIDs, l.ID)
	}
	for _, r := range n.Relations.Nodes {
		if r.Type == "blocks" {
			is.Blocks = append(is.Blocks, Relation{ID: r.ID, Blocker: n.ID, Blocked: r.RelatedIssue.ID})
		}
	}
	return is
}

// Issues reads the issues with ids, which exist. An ID with no issue is left out.
func (c *Client) Issues(ctx context.Context, ids []string) ([]Issue, error) {
	var all []Issue
	for start := 0; start < len(ids); start += 50 {
		chunk := ids[start:min(len(ids), start+50)]
		var out struct {
			Issues struct {
				Nodes []issueNode `json:"nodes"`
			} `json:"issues"`
		}
		q := `query($ids: [ID!]) { issues(first: 50, filter: { id: { in: $ids } }) { nodes { ` + issueFields + ` } } }`
		if err := c.do(ctx, q, map[string]any{"ids": chunk}, &out); err != nil {
			return nil, err
		}
		for _, n := range out.Issues.Nodes {
			all = append(all, n.issue())
		}
	}
	return all, nil
}

// IssueInput is one issue to create. ID is the client ID.
type IssueInput struct {
	ID          string   `json:"id"`
	TeamID      string   `json:"teamId"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	ProjectID   string   `json:"projectId,omitempty"`
	MilestoneID string   `json:"projectMilestoneId,omitempty"`
	ParentID    string   `json:"parentId,omitempty"`
	LabelIDs    []string `json:"labelIds,omitempty"`
	AssigneeID  string   `json:"assigneeId,omitempty"`
	DelegateID  string   `json:"delegateId,omitempty"`
}

// CreateIssues creates up to BatchSize issues in one transaction: all or none.
func (c *Client) CreateIssues(ctx context.Context, in []IssueInput) ([]Issue, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > BatchSize {
		return nil, fmt.Errorf("a batch holds at most %d issues", BatchSize)
	}
	var out struct {
		IssueBatchCreate struct {
			Issues []issueNode `json:"issues"`
		} `json:"issueBatchCreate"`
	}
	vars := map[string]any{"input": map[string]any{"issues": in}}
	q := `mutation($input: IssueBatchCreateInput!) { issueBatchCreate(input: $input) { issues { ` + issueFields + ` } } }`
	if err := c.do(ctx, q, vars, &out); err != nil {
		return nil, err
	}
	is := make([]Issue, 0, len(out.IssueBatchCreate.Issues))
	for _, n := range out.IssueBatchCreate.Issues {
		is = append(is, n.issue())
	}
	return is, nil
}

// Block makes blocker block blocked. Linear reuses an identical relation, so a second call is
// safe.
func (c *Client) Block(ctx context.Context, blocker, blocked string) (Relation, error) {
	var out struct {
		IssueRelationCreate struct {
			IssueRelation struct {
				ID string `json:"id"`
			} `json:"issueRelation"`
		} `json:"issueRelationCreate"`
	}
	vars := map[string]any{"input": map[string]any{"issueId": blocker, "relatedIssueId": blocked, "type": "blocks"}}
	err := c.do(ctx, `mutation($input: IssueRelationCreateInput!) { issueRelationCreate(input: $input) { issueRelation { id } } }`, vars, &out)
	return Relation{ID: out.IssueRelationCreate.IssueRelation.ID, Blocker: blocker, Blocked: blocked}, err
}

// Unblock deletes a relation.
func (c *Client) Unblock(ctx context.Context, relationID string) error {
	return c.do(ctx, `mutation($id: String!) { issueRelationDelete(id: $id) { success } }`, map[string]any{"id": relationID}, nil)
}

// IssueUpdate is the fields an update sets. A nil field is left as it is.
type IssueUpdate struct {
	Description *string `json:"description,omitempty"`
	StateID     *string `json:"stateId,omitempty"`
	AssigneeID  *string `json:"assigneeId,omitempty"`
}

// UpdateIssue changes one issue.
func (c *Client) UpdateIssue(ctx context.Context, id string, in IssueUpdate) error {
	vars := map[string]any{"id": id, "input": in}
	return c.do(ctx, `mutation($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success } }`, vars, nil)
}

// Comment adds a comment to an issue.
func (c *Client) Comment(ctx context.Context, issueID, body string) error {
	vars := map[string]any{"input": map[string]any{"issueId": issueID, "body": body}}
	return c.do(ctx, `mutation($input: CommentCreateInput!) { commentCreate(input: $input) { success } }`, vars, nil)
}

// notFound reports whether err is Linear's answer for an entity that does not exist.
func notFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && (strings.Contains(strings.ToLower(e.Message), "not found") || e.Code == "NOT_FOUND" ||
		strings.Contains(strings.ToLower(e.Message), "entity not found"))
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
