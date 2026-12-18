package breakdown

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/linear"
)

// planIssue is one issue a push creates.
type planIssue struct {
	Item  Item
	Team  *TeamRef
	Repo  string
	Epic  string
	Notes []string
}

// planChange is one pushed issue a push rewrites, comments on or cancels.
type planChange struct {
	Item    Item
	Row     pgdb.BreakdownIssue
	Changed []string
}

// plan is what a push does now. A push computes it again and applies it.
type plan struct {
	c    conn
	view View
	// NoProject is true for a Linear breakdown of one item: one issue needs no project.
	NoProject  bool
	ProjectNew bool
	// Grouped is true when the epics become milestones, or parent issues on GitHub: two or more
	// epics hold live items.
	Grouped    bool
	ParentRepo string
	Epics      []Epic
	Issues     []planIssue
	Relations  [][2]string
	Rewrites   []planChange
	Comments   []planChange
	Cancels    []planChange
	SiteLabels []string
	Blocking   []string
	read       trackerRead
	labels     []linear.Label
}

// clientID is the fixed ID Speccy gives a project, a milestone or an issue of a breakdown, so a
// retry after a timeout finds what the first try created instead of creating it again.
func clientID(breakdownID uuid.UUID, what string) string {
	return uuid.NewSHA1(breakdownID, []byte(what)).String()
}

// live reports whether an item still builds something: not removed from the doc, not canceled.
func (it Item) live() bool { return !it.Removed && !it.Canceled }

// textHash is the hash of an issue's text without the handoff, which changes on each push.
func textHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// itemText is the issue text of an item and its hash.
func (a *API) itemText(v View, handoffID uuid.UUID, verdict string, it Item) (body, hash string) {
	epic := ""
	if e := v.Body.epic(it.Epic); e != nil {
		epic = e.Title
	}
	stable := a.block(v, uuid.Nil, verdict, it.TraceIDs, it.ID)
	stable.Handoff = ""
	hash = textHash(issueBody(it, itemAnswers(v.Answers, it), epic, stable))
	return issueBody(it, itemAnswers(v.Answers, it), epic, a.block(v, handoffID, verdict, it.TraceIDs, it.ID)), hash
}

// criteriaChange names what changed between the criteria an issue quotes and the item's.
func criteriaChange(row pgdb.BreakdownIssue, it Item) []string {
	var old []Criterion
	_ = json.Unmarshal(row.Criteria, &old)
	if len(old) == 0 {
		// An issue pushed before Speccy stored its criteria: the update's own note says it.
		return it.Changed
	}
	var out []string
	for _, c := range it.Criteria {
		if !hasQuote(old, c.Quote) {
			out = append(out, "New: "+short(c.Quote))
		}
	}
	for _, c := range old {
		if !hasQuote(it.Criteria, c.Quote) {
			out = append(out, "Gone: "+short(c.Quote))
		}
	}
	return out
}

// makePlan reads the tracker and says what a push does now.
func (a *API) makePlan(ctx context.Context, v View) (plan, error) {
	p := plan{view: v}
	if v.Body.Target == nil {
		p.Blocking = append(p.Blocking, "Choose where the breakdown goes: a Linear site or GitHub Issues.")
		return p, nil
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		p.Blocking = append(p.Blocking, detail(err))
		return p, nil
	}
	p.c = c
	if v.Stale {
		p.Blocking = append(p.Blocking, fmt.Sprintf("The doc has version %d, and the breakdown quotes version %d. Update the breakdown to this version first.",
			v.CurrentVersion, v.VersionNumber))
	}
	if n := mustCount(v.Findings); n > 0 {
		p.Blocking = append(p.Blocking, fmt.Sprintf("The breakdown has %d MUST finding%s. Fix %s first.", n, plural(n), them(n)))
	}
	if p.read, err = c.read(ctx, v.Issues); err != nil {
		return p, err
	}
	rows := rowsByItem(v.Issues)
	var live []Item
	for _, it := range v.Body.Items {
		if it.live() {
			live = append(live, it)
		}
	}
	epicsWithItems := map[string]bool{}
	for _, it := range live {
		epicsWithItems[it.Epic] = true
	}
	p.Grouped = len(epicsWithItems) >= 2
	tracker := c.target.Tracker
	if tracker == TrackerLinear {
		p.NoProject = len(live) == 1 && !c.target.Existing && c.target.ProjectID == ""
		p.ProjectNew = !p.NoProject && c.target.ProjectID == ""
		if p.NoProject {
			p.Grouped = false
		}
	}
	if tracker == TrackerGitHub && p.Grouped {
		p.ParentRepo = v.firstRepo()
		if p.ParentRepo == "" {
			p.Blocking = append(p.Blocking, "The epics' parent issues need a repo: add an implemented-by link to the doc, or set an item's repo.")
		}
	}
	if p.Grouped {
		for _, e := range v.Body.Epics {
			if epicsWithItems[e.ID] && v.issueOf("epic", e.ID) == nil {
				p.Epics = append(p.Epics, e)
			}
		}
	}
	for _, it := range pushOrder(live) {
		if _, ok := rows[it.ID]; ok {
			continue
		}
		pi := planIssue{Item: it, Epic: it.Epic}
		switch tracker {
		case TrackerLinear:
			team, mapped := teamOf(c.site, it)
			pi.Team = team
			switch {
			case team == nil && len(it.Repos) > 0:
				p.Blocking = append(p.Blocking, fmt.Sprintf("%q changes %s, which maps to no team, and the Linear site %s has no default team. An admin sets one in Admin → Linear.",
					it.Title, it.Repos[0], c.site.Row.Name))
			case team == nil:
				p.Blocking = append(p.Blocking, fmt.Sprintf("%q names no repo, and the Linear site %s has no default team. Set the item's repo, or an admin sets a default team.",
					it.Title, c.site.Row.Name))
			case !mapped && len(it.Repos) > 0:
				pi.Notes = append(pi.Notes, fmt.Sprintf("%s maps to no team, so the issue goes to the default team %s.", it.Repos[0], team.Key))
			}
		case TrackerGitHub:
			pi.Repo = repoOf(it)
			if pi.Repo == "" {
				p.Blocking = append(p.Blocking, fmt.Sprintf("%q names no repo. A GitHub issue lives in a repo: set the item's repo.", it.Title))
			}
		}
		p.Issues = append(p.Issues, pi)
	}
	planned := map[string]bool{}
	for _, pi := range p.Issues {
		planned[pi.Item.ID] = true
	}
	for _, it := range live {
		for _, d := range it.DependsOn {
			dep := v.Body.item(d)
			if dep == nil || !dep.live() {
				continue
			}
			_, depPushed := rows[d]
			_, itPushed := rows[it.ID]
			// Two pushed items: the tracker owns their relation, and an edit wrote it already.
			if (planned[d] || depPushed) && (planned[it.ID] || itPushed) && (planned[d] || planned[it.ID]) {
				p.Relations = append(p.Relations, [2]string{d, it.ID})
			}
		}
	}
	for _, it := range v.Body.Items {
		row, ok := rows[it.ID]
		if !ok {
			continue
		}
		st := p.read.State[it.ID]
		if it.Removed && !it.Canceled {
			if !st.done() {
				p.Cancels = append(p.Cancels, planChange{Item: it, Row: row, Changed: []string{"Every trace ID it built left the doc."}})
			}
			continue
		}
		if !it.live() || row.VersionID == v.Row.VersionID || st.done() {
			continue
		}
		changed := criteriaChange(row, it)
		if len(changed) == 0 {
			continue
		}
		switch {
		case st.notStarted():
			p.Rewrites = append(p.Rewrites, planChange{Item: it, Row: row, Changed: changed})
		case it.Noted == nil || *it.Noted != v.Row.VersionID:
			p.Comments = append(p.Comments, planChange{Item: it, Row: row, Changed: changed})
		}
	}
	if tracker == TrackerLinear && len(c.site.Labels) > 0 && len(p.Issues) > 0 {
		if p.labels, err = c.linear.Labels(ctx); err != nil {
			return p, linearErr(c.site, err)
		}
		for _, name := range c.site.Labels {
			if !slices.ContainsFunc(p.labels, func(l linear.Label) bool { return l.TeamID == "" && strings.EqualFold(l.Name, name) }) {
				p.SiteLabels = append(p.SiteLabels, name)
			}
		}
	}
	return p, nil
}

// nothing reports whether the push would change nothing.
func (p plan) nothing() bool {
	return len(p.Issues) == 0 && len(p.Epics) == 0 && len(p.Relations) == 0 && len(p.Rewrites) == 0 &&
		len(p.Comments) == 0 && len(p.Cancels) == 0
}

// summaryAPI is the change summary of a plan.
func (p plan) summaryAPI(b Body) api.ChangeSummary {
	out := api.ChangeSummary{Milestones: []struct {
		Epic  string `json:"epic"`
		Title string `json:"title"`
	}{}, Issues: []struct {
		Assignee  *string      `json:"assignee,omitempty"`
		Delegate  *string      `json:"delegate,omitempty"`
		Item      string       `json:"item"`
		Labels    []string     `json:"labels"`
		Milestone *string      `json:"milestone,omitempty"`
		Notes     []string     `json:"notes"`
		Repo      *string      `json:"repo,omitempty"`
		Team      *api.TeamRef `json:"team,omitempty"`
		Title     string       `json:"title"`
	}{}, Relations: []struct {
		Blocked string `json:"blocked"`
		Blocker string `json:"blocker"`
	}{}, Rewrites: []api.SummaryIssue{}, Comments: []api.SummaryIssue{}, Cancels: []api.SummaryIssue{},
		SiteLabels: nonNil(p.SiteLabels), Blocking: nonNil(p.Blocking), Nothing: p.nothing()}
	if p.c.target.Tracker == "" {
		return out
	}
	out.Tracker = api.ChangeSummaryTracker(p.c.target.Tracker)
	switch p.c.target.Tracker {
	case TrackerLinear:
		out.Where = p.c.site.Row.Name
		if !p.NoProject {
			name := p.c.target.ProjectName
			if name == "" {
				name = p.view.Bundle.Title
			}
			pr := struct {
				Name string  `json:"name"`
				New  bool    `json:"new"`
				Url  *string `json:"url,omitempty"`
			}{Name: name, New: p.ProjectNew}
			if p.c.target.ProjectURL != "" {
				u := p.c.target.ProjectURL
				pr.Url = &u
			}
			out.Project = &pr
		}
	case TrackerGitHub:
		out.Where = "GitHub Issues"
		if p.ParentRepo != "" {
			out.ParentRepo = &p.ParentRepo
		}
	}
	for _, e := range p.Epics {
		out.Milestones = append(out.Milestones, struct {
			Epic  string `json:"epic"`
			Title string `json:"title"`
		}{Epic: e.ID, Title: e.Title})
	}
	for _, pi := range p.Issues {
		e := struct {
			Assignee  *string      `json:"assignee,omitempty"`
			Delegate  *string      `json:"delegate,omitempty"`
			Item      string       `json:"item"`
			Labels    []string     `json:"labels"`
			Milestone *string      `json:"milestone,omitempty"`
			Notes     []string     `json:"notes"`
			Repo      *string      `json:"repo,omitempty"`
			Team      *api.TeamRef `json:"team,omitempty"`
			Title     string       `json:"title"`
		}{Item: pi.Item.ID, Title: pi.Item.Title, Labels: []string{}, Notes: nonNil(pi.Notes)}
		if pi.Team != nil {
			e.Team = &api.TeamRef{Id: pi.Team.ID, Key: pi.Team.Key, Name: pi.Team.Name}
		}
		if pi.Repo != "" {
			r := pi.Repo
			e.Repo = &r
		}
		if p.Grouped {
			if ep := b.epic(pi.Epic); ep != nil {
				t := ep.Title
				e.Milestone = &t
			}
		}
		if p.c.target.Tracker == TrackerLinear {
			e.Labels = append(e.Labels, p.c.site.Labels...)
		}
		for _, l := range pi.Item.Labels {
			e.Labels = append(e.Labels, l.Name)
		}
		if as := effective(b, pi.Item); as != nil {
			name := as.Name
			if as.Kind == "agent" && p.c.target.Tracker == TrackerLinear {
				e.Delegate = &name
			} else {
				e.Assignee = &name
			}
		}
		out.Issues = append(out.Issues, e)
	}
	for _, r := range p.Relations {
		out.Relations = append(out.Relations, struct {
			Blocked string `json:"blocked"`
			Blocker string `json:"blocker"`
		}{Blocker: r[0], Blocked: r[1]})
	}
	ch := func(xs []planChange) []api.SummaryIssue {
		out := []api.SummaryIssue{}
		for _, x := range xs {
			out = append(out, api.SummaryIssue{Item: x.Item.ID, Title: x.Item.Title, Key: x.Row.IssueKey, Changed: nonNil(x.Changed)})
		}
		return out
	}
	out.Rewrites, out.Comments, out.Cancels = ch(p.Rewrites), ch(p.Comments), ch(p.Cancels)
	return out
}

// GetBreakdownPlan returns the change summary.
func (a *API) GetBreakdownPlan(ctx context.Context, req api.GetBreakdownPlanRequestObject) (api.GetBreakdownPlanResponseObject, error) {
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	p, err := a.makePlan(ctx, v)
	if err != nil {
		return nil, err
	}
	return api.GetBreakdownPlan200JSONResponse(p.summaryAPI(v.Body)), nil
}
