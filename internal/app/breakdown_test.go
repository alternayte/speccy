package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alternayte/speccy/internal/features/breakdown"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/model"
	"github.com/alternayte/speccy/internal/store/storetest"
)

const breakdownDoc = "---\ntype: note\ntitle: Pay\n---\n\n# Pay\n\n## Gateway\n\n" +
	"- **REQ-001:** The gateway MUST reject a request with no token.\n" +
	"- **REQ-002:** The gateway MUST log each rejected request.\n\n" +
	"## Retry\n\n" +
	"- **REQ-003:** The client MUST retry a refused call once.\n" +
	"- **REQ-004:** The client MUST wait one second before the retry.\n\n" +
	"## Decisions\n\n" +
	"- **DEC-001:** The store is Postgres.\n"

// The model proposes two epics and two items. It quotes one sentence the doc does not hold,
// names a trace ID the doc does not define, leaves REQ-004 out, and suggests one label with a
// quote, one label that does not exist and one with a quote the doc does not hold.
const breakdownProposal = `{
  "analysis": "The gateway comes first, then the retry.",
  "epics": [{"key": "e1", "title": "Gateway"}, {"key": "e2", "title": "Retry"}],
  "items": [
    {"key": "i1", "epic": "e1", "title": "Reject and log", "trace_ids": ["REQ-001", "REQ-002", "REQ-999"],
     "heading_path": [], "criteria": [{"doc": "", "quote": "The gateway MUST reject a request with no token."},
     {"doc": "", "quote": "The gateway is fast."}], "repos": [], "depends_on": [], "questions": [],
     "labels": [{"name": "security", "quote": "The gateway MUST reject a request with no token."},
                {"name": "nonexistent", "quote": "The gateway MUST log each rejected request."},
                {"name": "payments", "quote": "The gateway handles money."}]},
    {"key": "i2", "epic": "e2", "title": "Retry once", "trace_ids": ["REQ-003"], "heading_path": [],
     "criteria": [], "repos": [], "depends_on": ["i1"], "questions": [], "labels": []}
  ]
}`

// fakeIssue is one issue the fake Linear holds.
type fakeIssue struct {
	ID, Identifier, Title, Description, Team, State, Assignee, Delegate, Project, Milestone string
	Labels                                                                                  []string
}

// fakeLinear answers the GraphQL calls a breakdown makes. failBatch makes the next
// issueBatchCreate store its issues and then answer an error, as a timeout after the create
// does.
type fakeLinear struct {
	mu         sync.Mutex
	issues     map[string]*fakeIssue
	order      []string
	relations  map[string][2]string
	labels     []map[string]any
	projects   map[string]map[string]any
	milestones map[string][]map[string]any
	comments   map[string][]string
	failBatch  bool
	batches    int
}

var fakeTeams = []map[string]any{{"id": "t-pay", "key": "PAY", "name": "Payments"}, {"id": "t-web", "key": "WEB", "name": "Web"}}

func fakeStates() []map[string]any {
	return []map[string]any{
		{"id": "s-backlog", "name": "Backlog", "type": "backlog", "position": 0},
		{"id": "s-todo", "name": "Todo", "type": "unstarted", "position": 1},
		{"id": "s-doing", "name": "In Progress", "type": "started", "position": 2},
		{"id": "s-done", "name": "Done", "type": "completed", "position": 3},
		{"id": "s-cancel", "name": "Canceled", "type": "canceled", "position": 4},
	}
}

func (f *fakeLinear) start(t *testing.T) string {
	t.Helper()
	f.issues, f.relations, f.projects = map[string]*fakeIssue{}, map[string][2]string{}, map[string]map[string]any{}
	f.milestones, f.comments = map[string][]map[string]any{}, map[string][]string{}
	f.labels = []map[string]any{
		{"id": "l-sec", "name": "security", "isGroup": false, "team": map[string]any{"id": "t-pay"}, "parent": nil},
		{"id": "l-bug", "name": "bug", "isGroup": false, "team": nil, "parent": nil},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "lin_api_test" {
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": "bad key", "extensions": map[string]any{"code": "AUTHENTICATION_ERROR"}}}})
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data, errMsg := f.answer(req.Query, req.Variables)
		if errMsg != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": errMsg}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeLinear) node(is *fakeIssue) map[string]any {
	var state map[string]any
	for _, s := range fakeStates() {
		if s["id"] == is.State {
			state = s
		}
	}
	team := map[string]any{}
	for _, t := range fakeTeams {
		if t["id"] == is.Team {
			team = t
		}
	}
	rels := []any{}
	for id, rel := range f.relations {
		if rel[0] == is.ID {
			rels = append(rels, map[string]any{"id": id, "type": "blocks", "relatedIssue": map[string]any{"id": rel[1]}})
		}
	}
	labels := []any{}
	for _, l := range is.Labels {
		labels = append(labels, map[string]any{"id": l, "name": l})
	}
	ref := func(id string) any {
		if id == "" {
			return nil
		}
		return map[string]any{"id": id}
	}
	return map[string]any{"id": is.ID, "identifier": is.Identifier, "url": "https://linear.app/acme/issue/" + is.Identifier,
		"title": is.Title, "team": team, "state": state, "assignee": ref(is.Assignee), "delegate": ref(is.Delegate),
		"labels": map[string]any{"nodes": labels}, "relations": map[string]any{"nodes": rels}}
}

func (f *fakeLinear) answer(q string, v map[string]any) (any, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	input, _ := v["input"].(map[string]any)
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
	switch {
	case strings.Contains(q, "issueBatchCreate"):
		f.batches++
		var out []any
		for _, raw := range input["issues"].([]any) {
			in := raw.(map[string]any)
			id := str(in, "id")
			if _, dup := f.issues[id]; dup {
				return nil, "An issue with this id exists"
			}
			team := "PAY"
			if str(in, "teamId") == "t-web" {
				team = "WEB"
			}
			is := &fakeIssue{ID: id, Identifier: fmt.Sprintf("%s-%d", team, len(f.order)+1), Title: str(in, "title"),
				Description: str(in, "description"), Team: str(in, "teamId"), State: "s-backlog", Assignee: str(in, "assigneeId"),
				Delegate: str(in, "delegateId"), Project: str(in, "projectId"), Milestone: str(in, "projectMilestoneId"),
				Labels: toStrings(in["labelIds"])}
			f.issues[id] = is
			f.order = append(f.order, id)
			out = append(out, f.node(is))
		}
		if f.failBatch {
			f.failBatch = false
			return nil, "The request timed out"
		}
		return map[string]any{"issueBatchCreate": map[string]any{"issues": out}}, ""
	case strings.Contains(q, "issueRelationCreate"):
		for id, rel := range f.relations {
			if rel == [2]string{str(input, "issueId"), str(input, "relatedIssueId")} {
				return map[string]any{"issueRelationCreate": map[string]any{"issueRelation": map[string]any{"id": id}}}, ""
			}
		}
		id := fmt.Sprintf("rel-%d", len(f.relations)+1)
		f.relations[id] = [2]string{str(input, "issueId"), str(input, "relatedIssueId")}
		return map[string]any{"issueRelationCreate": map[string]any{"issueRelation": map[string]any{"id": id}}}, ""
	case strings.Contains(q, "issueRelationDelete"):
		delete(f.relations, v["id"].(string))
		return map[string]any{"issueRelationDelete": map[string]any{"success": true}}, ""
	case strings.Contains(q, "issueUpdate"):
		is := f.issues[v["id"].(string)]
		if d, ok := input["description"].(string); ok {
			is.Description = d
		}
		if s, ok := input["stateId"].(string); ok {
			is.State = s
		}
		if a, ok := input["assigneeId"].(string); ok {
			is.Assignee = a
		}
		return map[string]any{"issueUpdate": map[string]any{"success": true}}, ""
	case strings.Contains(q, "commentCreate"):
		f.comments[str(input, "issueId")] = append(f.comments[str(input, "issueId")], str(input, "body"))
		return map[string]any{"commentCreate": map[string]any{"success": true}}, ""
	case strings.Contains(q, "issueLabelCreate"):
		l := map[string]any{"id": "l-" + str(v, "name"), "name": v["name"], "isGroup": false, "team": nil, "parent": nil}
		f.labels = append(f.labels, l)
		return map[string]any{"issueLabelCreate": map[string]any{"issueLabel": l}}, ""
	case strings.Contains(q, "projectMilestoneCreate"):
		m := map[string]any{"id": input["id"], "name": input["name"]}
		pid := str(input, "projectId")
		f.milestones[pid] = append(f.milestones[pid], m)
		return map[string]any{"projectMilestoneCreate": map[string]any{"projectMilestone": m}}, ""
	case strings.Contains(q, "projectCreate"):
		teams := []any{}
		for _, t := range toStrings(input["teamIds"]) {
			teams = append(teams, map[string]any{"id": t})
		}
		p := map[string]any{"id": input["id"], "name": input["name"], "url": "https://linear.app/acme/project/x", "teams": map[string]any{"nodes": teams}}
		f.projects[str(input, "id")] = p
		return map[string]any{"projectCreate": map[string]any{"project": p}}, ""
	case strings.Contains(q, "projectUpdate"):
		return map[string]any{"projectUpdate": map[string]any{"success": true}}, ""
	case strings.Contains(q, "projectMilestones"):
		return map[string]any{"project": map[string]any{"projectMilestones": map[string]any{"nodes": nonNilList(f.milestones[str(v, "id")])}}}, ""
	case strings.Contains(q, "project(id"):
		p, ok := f.projects[str(v, "id")]
		if !ok {
			return nil, "Entity not found: Project"
		}
		return map[string]any{"project": p}, ""
	case strings.Contains(q, "viewer"):
		return map[string]any{"viewer": map[string]any{"id": "u1", "name": "Ann", "email": "ann@example.com", "active": true},
			"organization": map[string]any{"id": "org-1", "name": "Acme", "urlKey": "acme"}}, ""
	case strings.Contains(q, "teams("):
		return map[string]any{"teams": map[string]any{"nodes": fakeTeams, "pageInfo": map[string]any{"hasNextPage": false}}}, ""
	case strings.Contains(q, "team(id"):
		return map[string]any{"team": map[string]any{"states": map[string]any{"nodes": fakeStates()}}}, ""
	case strings.Contains(q, "issueLabels("):
		return map[string]any{"issueLabels": map[string]any{"nodes": f.labels, "pageInfo": map[string]any{"hasNextPage": false}}}, ""
	case strings.Contains(q, "users("):
		return map[string]any{"users": map[string]any{"nodes": []any{
			map[string]any{"id": "u1", "name": "Ann", "displayName": "ann", "email": "ann@example.com", "app": false, "active": true},
			map[string]any{"id": "a1", "name": "Builder bot", "displayName": "builder", "email": "", "app": true, "active": true},
		}, "pageInfo": map[string]any{"hasNextPage": false}}}, ""
	case strings.Contains(q, "issues("):
		var out []any
		for _, id := range toStrings(v["ids"]) {
			if is, ok := f.issues[id]; ok {
				out = append(out, f.node(is))
			}
		}
		return map[string]any{"issues": map[string]any{"nodes": nonNilList(out)}}, ""
	}
	return nil, "the fake does not know this call: " + q
}

func nonNilList[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

func (f *fakeLinear) byTitle(title string) *fakeIssue {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.order {
		if f.issues[id].Title == title {
			return f.issues[id]
		}
	}
	return nil
}

// TestBreakdown runs the breakdown from proposal to push and back: code rejects what the model
// invents, the checks block the push until a person fixes the breakdown, the push makes one
// project, its milestones, the issues in their teams with their labels, relations and agent,
// and a push that timed out creates nothing twice. After the push Linear owns the
// dependencies, a session takes ready items one at a time, and a new doc version rewrites an
// unstarted issue and comments on a started one (docs/specs/breakdown-overhaul.md).
func TestBreakdown(t *testing.T) {
	for _, eng := range storetest.Engines() {
		t.Run(eng.Name, func(t *testing.T) {
			e := newEnv(t, eng)
			fakeModels(t, e)
			tracePrefixes(t, e)
			e.edit(t, breakdownDoc)
			if r, _ := e.verdict(t); r != "build_ready" {
				t.Fatalf("fixture verdict %s", r)
			}
			e.app.Reviews.Gateway.Fake = model.BackendFunc(func(_ context.Context, _ string, c model.Call) (model.Raw, error) {
				if c.PromptVersion == breakdown.PromptPropose {
					return model.Raw{Text: breakdownProposal}, nil
				}
				return model.Raw{Text: `{}`}, nil
			})
			lin := &fakeLinear{}
			e.app.API.LinearURL = lin.start(t)
			sealer, err := kernel.NewSealer(bytes.Repeat([]byte{7}, 32))
			if err != nil {
				t.Fatal(err)
			}
			e.app.API.BreakdownAPI.Sealer = sealer

			// A key Linear refuses adds no site. A good key adds one, with its teams resolved.
			sr, err := e.app.API.CreateLinearSite(as("admin"), api.CreateLinearSiteRequestObject{Body: &api.LinearSiteInput{ApiKey: ptr("wrong")}})
			if code(err) != "linear_unauthorized" {
				t.Fatalf("a refused key: %v %v, want linear_unauthorized", sr, err)
			}
			sr, err = e.app.API.CreateLinearSite(as("admin"), api.CreateLinearSiteRequestObject{Body: &api.LinearSiteInput{
				ApiKey: ptr("lin_api_test"), DefaultTeamId: ptr("t-pay"), SiteLabels: &[]string{"speccy"},
				TeamMap: &[]struct {
					Repo   string `json:"repo"`
					TeamId string `json:"team_id"`
				}{{Repo: "acme/pay", TeamId: "t-pay"}, {Repo: "acme/web", TeamId: "t-web"}}}})
			if err != nil {
				t.Fatal(err)
			}
			site := api.LinearSite(sr.(api.CreateLinearSite201JSONResponse))
			if site.Name != "Acme" || site.DefaultTeam == nil || site.DefaultTeam.Key != "PAY" || len(site.TeamMap) != 2 {
				t.Fatalf("site %+v", site)
			}

			bd := propose(t, e)
			if bd.Target == nil || bd.Target.Tracker != api.BreakdownTargetTrackerLinear || bd.Target.Name != "Acme" {
				t.Fatalf("target %+v, want the only Linear site", bd.Target)
			}
			i1 := item(t, bd, "i1")
			if !slices.Equal(i1.TraceIds, []string{"REQ-001", "REQ-002"}) {
				t.Errorf("i1 trace IDs = %v; REQ-999 is not in the doc", i1.TraceIds)
			}
			for _, c := range i1.Criteria {
				if strings.Contains(c.Quote, "fast") {
					t.Errorf("a quote the doc does not hold became a criterion: %q", c.Quote)
				}
			}
			// Only the label that exists for the item's team and whose quote the doc holds stays.
			var suggestedLabels []string
			for _, l := range i1.Labels {
				if l.Suggested {
					suggestedLabels = append(suggestedLabels, l.Name)
				}
			}
			if !slices.Equal(suggestedLabels, []string{"security"}) {
				t.Errorf("i1 suggested labels %v, want security only", suggestedLabels)
			}
			if !hasFinding(bd, breakdown.CheckCoverage, "REQ-004") || !hasFinding(bd, breakdown.CheckCoverage, "DEC-001") {
				t.Fatalf("findings %+v, want coverage findings for REQ-004 and DEC-001", bd.Findings)
			}

			push := func(basedOn int64, cancel ...string) (api.PushResult, error) {
				body := &api.PushBreakdownJSONRequestBody{BasedOn: basedOn}
				if len(cancel) > 0 {
					body.Cancel = &cancel
				}
				r, err := e.app.API.PushBreakdown(as("author"), api.PushBreakdownRequestObject{DocId: e.b.ID, Body: body})
				if err != nil {
					return api.PushResult{}, err
				}
				return api.PushResult(r.(api.PushBreakdown200JSONResponse)), nil
			}
			plan := func() api.ChangeSummary {
				r, err := e.app.API.GetBreakdownPlan(as("author"), api.GetBreakdownPlanRequestObject{DocId: e.b.ID})
				if err != nil {
					t.Fatal(err)
				}
				return api.ChangeSummary(r.(api.GetBreakdownPlan200JSONResponse))
			}
			if _, err := push(bd.Revision); code(err) != "push_blocked" {
				t.Fatalf("push with MUST findings: %v, want push_blocked", err)
			}

			edit := func(ops ...api.BreakdownOp) (api.Breakdown, error) {
				r, err := e.app.API.EditBreakdown(as("author"), api.EditBreakdownRequestObject{DocId: e.b.ID,
					Body: &api.EditBreakdownJSONRequestBody{BasedOn: bd.Revision, Ops: ops}})
				if err != nil {
					return api.Breakdown{}, err
				}
				bd = api.Breakdown(r.(api.EditBreakdown200JSONResponse))
				return bd, nil
			}
			reason := "A decision needs no code."
			noBuild := api.BreakdownOpAnswerNoBuild
			if _, err := edit(api.BreakdownOp{Op: api.MoveTrace, TraceId: ptr("REQ-004"), To: ptr("i2")},
				api.BreakdownOp{Op: api.Cover, TraceId: ptr("DEC-001"), Answer: &noBuild, Reason: &reason}); err != nil {
				t.Fatal(err)
			}
			if bd.Must != 0 {
				t.Fatalf("findings %+v, want no MUST after the fixes", bd.Findings)
			}
			// A trace ID moved in from no item brings its definition.
			if i2 := item(t, bd, "i2"); !slices.ContainsFunc(i2.Criteria, func(c api.WorkItemCriterion) bool { return c.TraceId != nil && *c.TraceId == "REQ-004" }) {
				t.Errorf("i2 criteria %+v, want the definition of REQ-004", i2.Criteria)
			}

			// A split keeps each trace ID in an item, with its definition.
			if _, err := edit(api.BreakdownOp{Op: api.Split, Item: ptr("i1"), TraceIds: &[]string{"REQ-002"}}); err != nil {
				t.Fatal(err)
			}
			split := bd.Items[1]
			if !slices.Equal(split.TraceIds, []string{"REQ-002"}) || len(split.Criteria) != 1 || *split.Criteria[0].TraceId != "REQ-002" {
				t.Errorf("the new item %+v does not carry REQ-002 and its definition", split)
			}
			// Moving the last trace ID out of an item makes it an orphan.
			if _, err := edit(api.BreakdownOp{Op: api.MoveTrace, TraceId: ptr("REQ-002"), From: ptr(split.Id), To: ptr("i1")}); err != nil {
				t.Fatal(err)
			}
			if !hasItemFinding(bd, breakdown.CheckOrphan, split.Id) {
				t.Errorf("findings %+v, want an orphan finding on %s", bd.Findings, split.Id)
			}
			if _, err := edit(api.BreakdownOp{Op: api.RemoveItem, Item: ptr(split.Id)}); err != nil {
				t.Fatal(err)
			}
			// A cycle names both items.
			if _, err := edit(api.BreakdownOp{Op: api.SetDependencies, Item: ptr("i1"), DependsOn: &[]string{"i2"}}); err != nil {
				t.Fatal(err)
			}
			if !hasItemFinding(bd, breakdown.CheckCycle, "i1") || !hasItemFinding(bd, breakdown.CheckCycle, "i2") {
				t.Errorf("findings %+v, want a cycle finding on i1 and i2", bd.Findings)
			}
			if _, err := edit(api.BreakdownOp{Op: api.SetDependencies, Item: ptr("i1"), DependsOn: &[]string{}}); err != nil {
				t.Fatal(err)
			}
			// Each item goes to its repo's team. Two repos of two teams in one item is a MUST.
			if _, err := edit(api.BreakdownOp{Op: api.SetRepos, Item: ptr("i1"), Repos: &[]string{"acme/pay", "acme/web"}}); err != nil {
				t.Fatal(err)
			}
			if !hasItemFinding(bd, breakdown.CheckOneRepo, "i1") {
				t.Errorf("findings %+v, want one-repo on i1, whose repos belong to two teams", bd.Findings)
			}
			if _, err := edit(api.BreakdownOp{Op: api.SetRepos, Item: ptr("i1"), Repos: &[]string{"acme/pay"}},
				api.BreakdownOp{Op: api.SetRepos, Item: ptr("i2"), Repos: &[]string{"acme/web"}}); err != nil {
				t.Fatal(err)
			}
			if i2 := item(t, bd, "i2"); i2.Team == nil || i2.Team.Key != "WEB" || i2.Start.Now || !slices.Equal(i2.Start.After, []string{"i1"}) {
				t.Errorf("i2 team %+v start %+v, want WEB after i1", i2.Team, i2.Start)
			}
			// A removed suggestion stays removed, and a person adds an existing label.
			if _, err := edit(api.BreakdownOp{Op: api.RemoveLabel, Item: ptr("i1"), LabelId: ptr("l-sec")},
				api.BreakdownOp{Op: api.AddLabel, Item: ptr("i2"), Label: &struct {
					Id   string `json:"id"`
					Name string `json:"name"`
				}{Id: "l-bug", Name: "bug"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := edit(api.BreakdownOp{Op: api.AddLabel, Item: ptr("i2"), Label: &struct {
				Id   string `json:"id"`
				Name string `json:"name"`
			}{Id: "l-sec", Name: "security"}}); code(err) != "no_label" {
				t.Errorf("adding a PAY label to a WEB item: %v, want no_label", err)
			}
			// An epic's default agent goes to each of its items with none.
			agent := api.Assignee{Kind: api.AssigneeKindAgent, Id: "a1", Name: "Builder bot"}
			if _, err := edit(api.BreakdownOp{Op: api.SetEpicDefault, Epic: ptr(item(t, bd, "i2").Epic), Assignee: &agent}); err != nil {
				t.Fatal(err)
			}

			// The change summary says what the push makes before it makes anything.
			sum := plan()
			if sum.Project == nil || !sum.Project.New || len(sum.Milestones) != 2 || len(sum.Issues) != 2 || len(sum.Relations) != 1 ||
				!slices.Equal(sum.SiteLabels, []string{"speccy"}) || len(sum.Blocking) != 0 {
				t.Fatalf("summary %+v", sum)
			}
			if lin.batches != 0 {
				t.Fatal("the change summary wrote to Linear")
			}

			// A push whose create answered no result, as a timeout does, created the issues;
			// the next push finds them by their fixed IDs and creates none twice.
			if _, err := push(bd.Revision - 1); code(err) != "breakdown_changed" {
				t.Errorf("push on an old revision: %v, want breakdown_changed", err)
			}
			lin.failBatch = true
			if _, err := push(bd.Revision); code(err) != "push_failed" {
				t.Fatalf("a push whose create timed out: %v, want push_failed", err)
			}
			g, err := e.app.API.GetBreakdown(as("author"), api.GetBreakdownRequestObject{DocId: e.b.ID})
			if err != nil {
				t.Fatal(err)
			}
			bd = api.Breakdown(g.(api.GetBreakdown200JSONResponse))
			out, err := push(bd.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if len(lin.issues) != 2 || len(lin.projects) != 1 || len(lin.relations) != 1 {
				t.Fatalf("Linear holds %d issues, %d projects, %d relations; want 2, 1, 1 (done: %v)", len(lin.issues), len(lin.projects), len(lin.relations), out.Done)
			}
			retry := lin.byTitle("Retry once")
			gate := lin.byTitle("Reject and log")
			if retry.Team != "t-web" || retry.Delegate != "a1" || retry.Milestone == "" || retry.Project == "" ||
				!slices.Contains(retry.Labels, "l-speccy") || !slices.Contains(retry.Labels, "l-bug") {
				t.Errorf("the retry issue is %+v, want team WEB, the agent as delegate, a milestone, the project and its labels", retry)
			}
			if slices.Contains(gate.Labels, "l-sec") || !strings.Contains(gate.Description, "Repo: acme/pay") {
				t.Errorf("the gate issue is %+v, want no removed label and its repo named", gate)
			}
			blk, ok := breakdown.ParseBlock(retry.Description)
			if !ok || blk.Bundle != e.b.Slug || !slices.Equal(blk.TraceIDs, []string{"REQ-003", "REQ-004"}) {
				t.Errorf("Speccy block %+v (ok %v) in:\n%s", blk, ok, retry.Description)
			}
			hs, err := e.app.API.ListHandoffs(as("author"), api.ListHandoffsRequestObject{DocId: e.b.ID})
			if err != nil {
				t.Fatal(err)
			}
			if items := hs.(api.ListHandoffs200JSONResponse).Items; len(items) != 1 || items[0].Label == nil || *items[0].Label != "breakdown" {
				t.Errorf("handoffs %+v, want one with the label breakdown", items)
			}
			if again := plan(); !again.Nothing {
				t.Errorf("after the push the summary is %+v, want nothing", again)
			}

			// Linear owns the dependencies now: a relation removed there is gone in Speccy.
			lin.mu.Lock()
			for id := range lin.relations {
				delete(lin.relations, id)
			}
			lin.mu.Unlock()
			rt, err := e.app.API.ReadBreakdownTracker(as("author"), api.ReadBreakdownTrackerRequestObject{DocId: e.b.ID})
			if err != nil {
				t.Fatal(err)
			}
			bd = api.Breakdown(rt.(api.ReadBreakdownTracker200JSONResponse))
			if deps := item(t, bd, "i2").DependsOn; len(deps) != 0 {
				t.Errorf("i2 depends on %v after Linear dropped the relation", deps)
			}
			// A dependency added in Speccy reaches Linear at once.
			if _, err := edit(api.BreakdownOp{Op: api.SetDependencies, Item: ptr("i2"), DependsOn: &[]string{"i1"}}); err != nil {
				t.Fatal(err)
			}
			if len(lin.relations) != 1 {
				t.Errorf("Linear holds %d relations after the edit, want 1", len(lin.relations))
			}

			// Sessions take ready items one at a time: i2 waits for i1, and is delegated.
			take := func() (api.WorkItemPacket, error) {
				r, err := e.app.API.TakeWorkItem(as("author"), api.TakeWorkItemRequestObject{DocId: e.b.ID})
				if err != nil {
					return api.WorkItemPacket{}, err
				}
				return api.WorkItemPacket(r.(api.TakeWorkItem200JSONResponse)), nil
			}
			first, err := take()
			if err != nil {
				t.Fatal(err)
			}
			if first.Item.Id != "i1" || lin.byTitle("Reject and log").State != "s-doing" {
				t.Errorf("took %s, gate state %s; want i1, started", first.Item.Id, lin.byTitle("Reject and log").State)
			}
			if _, err := take(); code(err) != "no_ready_item" {
				t.Errorf("a second take: %v, want no_ready_item", err)
			}

			// A new version: the started i1 gets a comment and keeps its text; the unstarted i2
			// gets the new text.
			doc2 := strings.Replace(breakdownDoc, "retry a refused call once", "retry a refused call twice", 1)
			doc2 = strings.Replace(doc2, "reject a request with no token", "reject a request with no valid token", 1)
			e.edit(t, doc2)
			g, err = e.app.API.GetBreakdown(as("author"), api.GetBreakdownRequestObject{DocId: e.b.ID})
			if err != nil {
				t.Fatal(err)
			}
			bd = api.Breakdown(g.(api.GetBreakdown200JSONResponse))
			if _, err := push(bd.Revision); code(err) != "push_blocked" {
				t.Errorf("push of a stale breakdown: %v, want push_blocked", err)
			}
			u, err := e.app.API.UpdateBreakdown(as("author"), api.UpdateBreakdownRequestObject{DocId: e.b.ID,
				Body: &api.UpdateBreakdownJSONRequestBody{BasedOn: bd.Revision}})
			if err != nil {
				t.Fatal(err)
			}
			bd = api.Breakdown(u.(api.UpdateBreakdown200JSONResponse))
			if _, err := e.app.API.ReadBreakdownTracker(as("author"), api.ReadBreakdownTrackerRequestObject{DocId: e.b.ID}); err != nil {
				t.Fatal(err)
			}
			sum = plan()
			if len(sum.Rewrites) != 1 || sum.Rewrites[0].Item != "i2" || len(sum.Comments) != 1 || sum.Comments[0].Item != "i1" {
				t.Fatalf("summary rewrites %+v comments %+v, want i2 rewritten and i1 commented", sum.Rewrites, sum.Comments)
			}
			g, _ = e.app.API.GetBreakdown(as("author"), api.GetBreakdownRequestObject{DocId: e.b.ID})
			bd = api.Breakdown(g.(api.GetBreakdown200JSONResponse))
			if _, err := push(bd.Revision); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(lin.byTitle("Retry once").Description, "twice") || strings.Contains(lin.byTitle("Reject and log").Description, "valid token") {
				t.Errorf("descriptions after the sync: retry %q, gate %q", lin.byTitle("Retry once").Description, lin.byTitle("Reject and log").Description)
			}
			if len(lin.comments[gate.ID]) != 1 {
				t.Errorf("the started gate issue got %d comments, want 1", len(lin.comments[gate.ID]))
			}
			// The started item's packet quotes the text its issue holds.
			wi, err := e.app.API.GetWorkItem(as("member"), api.GetWorkItemRequestObject{Params: api.GetWorkItemParams{Ref: gate.Identifier}})
			if err != nil {
				t.Fatal(err)
			}
			w := api.WorkItemPacket(wi.(api.GetWorkItem200JSONResponse))
			if !w.NewerVersion || slices.ContainsFunc(w.Item.Criteria, func(c api.WorkItemCriterion) bool { return strings.Contains(c.Quote, "valid token") }) {
				t.Errorf("the gate packet: newer %v, criteria %+v; want the pushed text", w.NewerVersion, w.Item.Criteria)
			}
			if again := plan(); !again.Nothing {
				t.Errorf("a second sync would change %+v", again)
			}
		})
	}
}

func item(t *testing.T, b api.Breakdown, id string) api.WorkItem {
	t.Helper()
	for _, it := range b.Items {
		if it.Id == id {
			return it
		}
	}
	t.Fatalf("the breakdown has no item %s", id)
	return api.WorkItem{}
}

func hasFinding(b api.Breakdown, slug, traceID string) bool {
	return slices.ContainsFunc(b.Findings, func(f api.BreakdownFinding) bool {
		return f.Slug == slug && f.TraceId != nil && *f.TraceId == traceID
	})
}

func hasItemFinding(b api.Breakdown, slug, itemID string) bool {
	return slices.ContainsFunc(b.Findings, func(f api.BreakdownFinding) bool {
		return f.Slug == slug && slices.Contains(f.Items, itemID)
	})
}

func code(err error) string {
	if ke, ok := kernel.AsError(err); ok {
		return ke.Code
	}
	return ""
}

func toStrings(v any) []string {
	var out []string
	if xs, ok := v.([]any); ok {
		for _, x := range xs {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// propose queues a breakdown proposal, waits for its job, and returns the breakdown
// (docs/specs/breakdown-proposal-job.md).
func propose(t *testing.T, e *env) api.Breakdown {
	t.Helper()
	ctx := as("author")
	res, err := e.app.API.ProposeBreakdown(ctx, api.ProposeBreakdownRequestObject{DocId: e.b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if p := api.BreakdownProposal(res.(api.ProposeBreakdown202JSONResponse)); p.Status != api.BreakdownProposalStatusQueued {
		t.Fatalf("proposal status %s, want queued", p.Status)
	}
	for range 500 {
		got, err := e.app.API.GetBreakdownProposal(ctx, api.GetBreakdownProposalRequestObject{DocId: e.b.ID})
		if err != nil {
			t.Fatal(err)
		}
		p := api.BreakdownProposal(got.(api.GetBreakdownProposal200JSONResponse))
		if p.Status == api.BreakdownProposalStatusFailed {
			t.Fatalf("the proposal failed: %v", *p.Error)
		}
		if p.Status == api.BreakdownProposalStatusComplete {
			out, err := e.app.API.GetBreakdown(ctx, api.GetBreakdownRequestObject{DocId: e.b.ID})
			if err != nil {
				t.Fatal(err)
			}
			return api.Breakdown(out.(api.GetBreakdown200JSONResponse))
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the proposal did not end")
	return api.Breakdown{}
}
