package breakdown

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/speccy/internal/features/version"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/linear"
	"github.com/alternayte/speccy/internal/source/github"
)

// The trackers a breakdown goes to.
const (
	TrackerLinear = "linear"
	TrackerGitHub = "github"
)

// conn is an open target: a Linear site with its client, or GitHub with its client.
type conn struct {
	target Target
	site   site
	linear *linear.Client
	gh     *github.Client
}

// githubClient is Speccy's GitHub client, or nil when it holds no GitHub credential.
func (a *API) githubClient(ctx context.Context) (*github.Client, error) {
	if a.GitHub == nil {
		return nil, nil
	}
	return a.GitHub(ctx, "")
}

// open opens the target of a breakdown.
func (a *API) open(ctx context.Context, t *Target) (conn, error) {
	if t == nil {
		return conn{}, kernel.Invalid("no_target", "Choose where the breakdown goes: a Linear site or GitHub Issues.")
	}
	switch t.Tracker {
	case TrackerLinear:
		s, err := a.loadSite(ctx, t.Site)
		if err != nil {
			return conn{}, err
		}
		c, err := a.client(s)
		if err != nil {
			return conn{}, err
		}
		return conn{target: *t, site: s, linear: c}, nil
	case TrackerGitHub:
		c, err := a.githubClient(ctx)
		if err != nil {
			return conn{}, err
		}
		if c == nil {
			return conn{}, kernel.Invalid("no_github", "Speccy has no GitHub credential, so it cannot write GitHub issues. An admin connects GitHub in Admin → GitHub.")
		}
		return conn{target: *t, gh: c}, nil
	}
	return conn{}, kernel.Invalid("bad_tracker", "The tracker must be linear or github.")
}

// chooseTarget picks where a new breakdown goes: the tracker the caller names, else the
// bundle's last target, else the first Linear site, else GitHub. nil when there is none.
func (a *API) chooseTarget(ctx context.Context, tracker string, siteID *uuid.UUID, last *Target) (*Target, error) {
	ss, err := a.sites(ctx)
	if err != nil {
		return nil, err
	}
	switch tracker {
	case TrackerLinear:
		if siteID != nil {
			s, err := a.loadSite(ctx, *siteID)
			if err != nil {
				return nil, err
			}
			return &Target{Tracker: TrackerLinear, Site: s.Row.ID}, nil
		}
		if len(ss) == 0 {
			return nil, kernel.Invalid("no_linear_site", "No Linear site exists. An admin adds one in Admin → Linear.")
		}
		return &Target{Tracker: TrackerLinear, Site: ss[0].Row.ID}, nil
	case TrackerGitHub:
		return &Target{Tracker: TrackerGitHub}, nil
	case "":
	default:
		return nil, kernel.Invalid("bad_tracker", "The tracker must be linear or github.")
	}
	if last != nil {
		keep := *last
		keep.ProjectID, keep.ProjectName, keep.ProjectURL, keep.Existing = "", "", "", false
		return &keep, nil
	}
	if len(ss) > 0 {
		return &Target{Tracker: TrackerLinear, Site: ss[0].Row.ID}, nil
	}
	if c, err := a.githubClient(ctx); err == nil && c != nil {
		return &Target{Tracker: TrackerGitHub}, nil
	}
	return nil, nil
}

// teamOf is the Linear team of an item: its repo's team, else the site's default team.
func teamOf(s site, it Item) (team *TeamRef, mapped bool) {
	if len(it.Repos) > 0 {
		return s.teamFor(it.Repos[0])
	}
	return s.Default, false
}

// repoOf is the GitHub repo of an item.
func repoOf(it Item) string {
	if len(it.Repos) > 0 {
		return it.Repos[0]
	}
	return ""
}

// ListBreakdownTargets lists where a breakdown can go.
func (a *API) ListBreakdownTargets(ctx context.Context, req api.ListBreakdownTargetsRequestObject) (api.ListBreakdownTargetsResponseObject, error) {
	if _, err := version.Bundle(ctx, a.DB.Queries(), a.Workspace, req.DocId); err != nil {
		return nil, err
	}
	ss, err := a.sites(ctx)
	if err != nil {
		return nil, err
	}
	out := api.ListBreakdownTargets200JSONResponse{Items: []api.Target{}}
	for _, s := range ss {
		id := s.Row.ID
		out.Items = append(out.Items, api.Target{Tracker: api.TargetTrackerLinear, SiteId: &id, Name: s.Row.Name, Ready: true})
	}
	gh := api.Target{Tracker: api.TargetTrackerGithub, Name: "GitHub Issues"}
	if c, err := a.githubClient(ctx); err == nil && c != nil {
		gh.Ready = true
	} else {
		r := "Speccy has no GitHub credential."
		gh.Reason = &r
	}
	out.Items = append(out.Items, gh)
	return out, nil
}

// ListBreakdownAssignees lists the people and the agents of the breakdown's target.
func (a *API) ListBreakdownAssignees(ctx context.Context, req api.ListBreakdownAssigneesRequestObject) (api.ListBreakdownAssigneesResponseObject, error) {
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(deref(req.Params.Query)))
	var list []Assignee
	switch c.target.Tracker {
	case TrackerLinear:
		users, err := c.linear.Users(ctx)
		if err != nil {
			return nil, linearErr(c.site, err)
		}
		for _, u := range users {
			name := firstNonEmpty(u.DisplayName, u.Name, u.Email)
			if query != "" && !strings.Contains(strings.ToLower(name+" "+u.Name+" "+u.Email), query) {
				continue
			}
			kind := "person"
			if u.App {
				kind = "agent"
			}
			list = append(list, Assignee{Kind: kind, ID: u.ID, Name: name})
		}
	case TrackerGitHub:
		repo := v.firstRepo()
		if id := deref(req.Params.Item); id != "" {
			if it := v.Body.item(id); it != nil && repoOf(*it) != "" {
				repo = repoOf(*it)
			}
		}
		if repo == "" {
			return nil, kernel.Invalid("no_repo", "Name the item's repo first: GitHub lists the assignees of a repo.")
		}
		people, err := c.gh.Assignees(ctx, repo)
		if err != nil {
			return nil, err
		}
		for _, u := range people {
			if query != "" && !strings.Contains(strings.ToLower(u.Login), query) {
				continue
			}
			kind := "person"
			if u.Type == "Bot" {
				kind = "agent"
			}
			list = append(list, Assignee{Kind: kind, ID: u.Login, Name: u.Login})
		}
	}
	out := api.ListBreakdownAssignees200JSONResponse{Items: []api.Assignee{}}
	// Agents are listed apart from people: first, so a builder agent is one click away.
	for _, kind := range []string{"agent", "person"} {
		for _, as := range list {
			if as.Kind == kind {
				out.Items = append(out.Items, *assigneeAPI(&as))
			}
		}
	}
	return out, nil
}

// firstRepo is the doc's first implemented-by repo, else the first repo an item names.
func (v View) firstRepo() string {
	if len(v.Repos) > 0 {
		return v.Repos[0]
	}
	for _, it := range v.Body.Items {
		if r := repoOf(it); r != "" {
			return r
		}
	}
	return ""
}

// itemLabels lists the labels an item can take on its target.
func (a *API) itemLabels(ctx context.Context, c conn, it Item) ([]linear.Label, error) {
	switch c.target.Tracker {
	case TrackerLinear:
		team, _ := teamOf(c.site, it)
		if team == nil {
			return nil, kernel.Invalid("no_team",
				"The item %q has no team: its repo maps to none, and the Linear site %s has no default team.", it.Title, c.site.Row.Name)
		}
		all, err := c.linear.Labels(ctx)
		if err != nil {
			return nil, linearErr(c.site, err)
		}
		return linear.ForTeam(all, team.ID), nil
	case TrackerGitHub:
		repo := repoOf(it)
		if repo == "" {
			return nil, kernel.Invalid("no_repo", "Name the item's repo first: GitHub labels belong to a repo.")
		}
		names, err := c.gh.Labels(ctx, repo)
		if err != nil {
			return nil, err
		}
		out := make([]linear.Label, 0, len(names))
		for _, n := range names {
			out = append(out, linear.Label{ID: n, Name: n})
		}
		return out, nil
	}
	return nil, nil
}

// ListBreakdownLabels lists the labels one item can take.
func (a *API) ListBreakdownLabels(ctx context.Context, req api.ListBreakdownLabelsRequestObject) (api.ListBreakdownLabelsResponseObject, error) {
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	it := v.Body.item(req.Params.Item)
	if it == nil {
		return nil, kernel.NotFound("no_item", "The breakdown has no item %q.", req.Params.Item)
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		return nil, err
	}
	labels, err := a.itemLabels(ctx, c, *it)
	if err != nil {
		return nil, err
	}
	out := api.ListBreakdownLabels200JSONResponse{Items: []struct {
		Group  *string `json:"group,omitempty"`
		Id     string  `json:"id"`
		Name   string  `json:"name"`
		Single bool    `json:"single"`
	}{}}
	for _, l := range labels {
		e := struct {
			Group  *string `json:"group,omitempty"`
			Id     string  `json:"id"`
			Name   string  `json:"name"`
			Single bool    `json:"single"`
		}{Id: l.ID, Name: l.Name, Single: l.Single}
		if l.Group != "" {
			g := l.Group
			e.Group = &g
		}
		out.Items = append(out.Items, e)
	}
	return out, nil
}

// ListBreakdownProjects lists the open projects of the breakdown's Linear site.
func (a *API) ListBreakdownProjects(ctx context.Context, req api.ListBreakdownProjectsRequestObject) (api.ListBreakdownProjectsResponseObject, error) {
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	if v.Body.Target == nil || v.Body.Target.Tracker != TrackerLinear {
		return nil, kernel.Invalid("not_linear", "Only a breakdown that goes to Linear has a project.")
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		return nil, err
	}
	ps, err := c.linear.Projects(ctx)
	if err != nil {
		return nil, linearErr(c.site, err)
	}
	out := api.ListBreakdownProjects200JSONResponse{Items: []struct {
		Id   string `json:"id"`
		Name string `json:"name"`
		Url  string `json:"url"`
	}{}}
	for _, p := range ps {
		out.Items = append(out.Items, struct {
			Id   string `json:"id"`
			Name string `json:"name"`
			Url  string `json:"url"`
		}{Id: p.ID, Name: p.Name, Url: p.URL})
	}
	return out, nil
}

// setTarget checks a set_target op before the edit: the site exists, the project exists.
func (a *API) checkTarget(ctx context.Context, op *Op) error {
	switch op.Tracker {
	case TrackerLinear:
		if op.Site == nil {
			return kernel.Invalid("no_site", "Name the Linear site.")
		}
		s, err := a.loadSite(ctx, *op.Site)
		if err != nil {
			return err
		}
		if op.Project != "" {
			c, err := a.client(s)
			if err != nil {
				return err
			}
			p, ok, err := c.GetProject(ctx, op.Project)
			if err != nil {
				return linearErr(s, err)
			}
			if !ok {
				return kernel.NotFound("no_project", "The Linear site %s has no project %s.", s.Row.Name, op.Project)
			}
			op.projectName, op.projectURL = p.Name, p.URL
		}
	case TrackerGitHub:
		if op.Project != "" {
			return kernel.Invalid("bad_project", "GitHub Issues has no project. Leave project empty.")
		}
	default:
		return kernel.Invalid("bad_tracker", "The tracker must be linear or github.")
	}
	return nil
}

// applyTarget sets the target of a breakdown. A breakdown with pushed issues keeps its
// tracker, so one tracker holds the whole breakdown.
func applyTarget(b *Body, op Op, pushed bool) error {
	if pushed && b.Target != nil {
		same := b.Target.Tracker == op.Tracker && (op.Tracker != TrackerLinear || op.Site != nil && b.Target.Site == *op.Site)
		if !same {
			return kernel.Conflict("breakdown_pushed",
				"This breakdown has issues in its tracker, so it stays there. A new proposal can go elsewhere once nothing is pushed.")
		}
		if op.Project != b.Target.ProjectID && b.Target.ProjectID != "" {
			return kernel.Conflict("breakdown_pushed", "This breakdown has issues in its project, so it stays in that project.")
		}
	}
	t := &Target{Tracker: op.Tracker}
	if op.Site != nil {
		t.Site = *op.Site
	}
	if op.Project != "" {
		t.ProjectID, t.ProjectName, t.ProjectURL, t.Existing = op.Project, op.projectName, op.projectURL, true
	}
	if b.Target != nil && pushed {
		t.ProjectID, t.ProjectName, t.ProjectURL, t.Existing = b.Target.ProjectID, b.Target.ProjectName, b.Target.ProjectURL, b.Target.Existing
	}
	changed := b.Target == nil || b.Target.Tracker != t.Tracker || b.Target.Site != t.Site
	b.Target = t
	if changed {
		// Label IDs belong to one tracker: suggest them again for the new one.
		for i := range b.Items {
			b.Items[i].Labels = nil
			b.Items[i].Rejected = nil
		}
	}
	return nil
}

// labelOp checks one add_label against the labels the item can take.
func (a *API) checkLabel(ctx context.Context, b Body, op Op) error {
	it := b.item(op.Item)
	if it == nil {
		return kernel.NotFound("no_item", "The breakdown has no item %q.", op.Item)
	}
	if op.Label == nil || strings.TrimSpace(op.Label.ID) == "" {
		return kernel.Invalid("no_label", "Name the label to add.")
	}
	c, err := a.open(ctx, b.Target)
	if err != nil {
		return err
	}
	labels, err := a.itemLabels(ctx, c, *it)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(labels, func(l linear.Label) bool { return l.ID == op.Label.ID })
	if i < 0 {
		return kernel.Invalid("no_label", "The item %q cannot take the label %s: its team or repo has no such label.", it.Title, op.Label.Name)
	}
	op.Label.Name = labels[i].Name
	if g := labels[i]; g.Single && g.Group != "" {
		for _, other := range labels {
			if other.Group == g.Group && other.ID != g.ID && slices.ContainsFunc(it.Labels, func(l ItemLabel) bool { return l.ID == other.ID }) {
				return kernel.Invalid("single_group", "The label group %s allows one label per issue, and %q has %s. Remove it first.",
					g.Group, it.Title, other.Name)
			}
		}
	}
	return nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}
