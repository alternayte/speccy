package breakdown

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/source/github"
	"github.com/alternayte/speccy/internal/store"
)

type githubIssue = github.IssueState

// inProgressLabel is the GitHub label that says an issue is started: GitHub has no started
// state.
const inProgressLabel = "in progress"

// rowsByItem are the item rows of a push, by item ID.
func rowsByItem(rows []pgdb.BreakdownIssue) map[string]pgdb.BreakdownIssue {
	out := map[string]pgdb.BreakdownIssue{}
	for _, r := range rows {
		if r.Kind == "item" {
			out[r.ItemID] = r
		}
	}
	return out
}

// ghRef reads a GitHub issue row: its repo, its number and its ID.
func ghRef(r pgdb.BreakdownIssue) (repo string, number int, id int64) {
	repo, n, _ := strings.Cut(r.IssueKey, "#")
	number, _ = strconv.Atoi(n)
	id, _ = strconv.ParseInt(r.IssueRef, 10, 64)
	return repo, number, id
}

// writeDependencies writes to the tracker each dependency between two pushed items that an edit
// added or removed. The tracker owns these after the push, so it changes first.
func (a *API) writeDependencies(ctx context.Context, before, after Body, rows []pgdb.BreakdownIssue) error {
	issues := rowsByItem(rows)
	type pair struct{ blocker, blocked string }
	var add, del []pair
	for _, it := range after.Items {
		if _, ok := issues[it.ID]; !ok {
			continue
		}
		var was []string
		if old := before.item(it.ID); old != nil {
			was = old.DependsOn
		}
		for _, d := range it.DependsOn {
			if _, ok := issues[d]; ok && !slices.Contains(was, d) {
				add = append(add, pair{d, it.ID})
			}
		}
		for _, d := range was {
			if _, ok := issues[d]; ok && !slices.Contains(it.DependsOn, d) {
				del = append(del, pair{d, it.ID})
			}
		}
	}
	if len(add) == 0 && len(del) == 0 {
		return nil
	}
	c, err := a.open(ctx, before.Target)
	if err != nil {
		return err
	}
	for _, p := range add {
		if err := c.block(ctx, issues[p.blocker], issues[p.blocked]); err != nil {
			return err
		}
	}
	for _, p := range del {
		if err := c.unblock(ctx, issues[p.blocker], issues[p.blocked]); err != nil {
			return err
		}
	}
	return nil
}

// block makes blocker block blocked in the tracker. A second call is safe.
func (c conn) block(ctx context.Context, blocker, blocked pgdb.BreakdownIssue) error {
	switch c.target.Tracker {
	case TrackerLinear:
		if _, err := c.linear.Block(ctx, blocker.IssueRef, blocked.IssueRef); err != nil {
			return linearErr(c.site, err)
		}
	case TrackerGitHub:
		repo, number, _ := ghRef(blocked)
		_, _, id := ghRef(blocker)
		existing, err := c.gh.BlockedBy(ctx, repo, number)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(existing, func(is githubIssue) bool { return is.ID == id }) {
			return nil
		}
		return c.gh.AddBlockedBy(ctx, repo, number, id)
	}
	return nil
}

// unblock deletes the relation that blocker blocks blocked.
func (c conn) unblock(ctx context.Context, blocker, blocked pgdb.BreakdownIssue) error {
	switch c.target.Tracker {
	case TrackerLinear:
		is, err := c.linear.Issues(ctx, []string{blocker.IssueRef})
		if err != nil {
			return linearErr(c.site, err)
		}
		for _, i := range is {
			for _, r := range i.Blocks {
				if r.Blocked == blocked.IssueRef {
					if err := c.linear.Unblock(ctx, r.ID); err != nil {
						return linearErr(c.site, err)
					}
				}
			}
		}
	case TrackerGitHub:
		repo, number, _ := ghRef(blocked)
		_, _, id := ghRef(blocker)
		return c.gh.RemoveBlockedBy(ctx, repo, number, id)
	}
	return nil
}

// trackerRead is what the tracker says about the pushed items.
type trackerRead struct {
	// State is the state of each pushed item's issue, by item ID.
	State map[string]*TrackerState
	// Blockers are the pushed items that block each pushed item, by item ID.
	Blockers map[string][]string
	// Missing are the pushed items whose issue the tracker no longer has.
	Missing []string
}

// read reads the pushed items back from the tracker.
func (c conn) read(ctx context.Context, rows []pgdb.BreakdownIssue) (trackerRead, error) {
	issues := rowsByItem(rows)
	out := trackerRead{State: map[string]*TrackerState{}, Blockers: map[string][]string{}}
	if len(issues) == 0 {
		return out, nil
	}
	itemOf := map[string]string{}
	for id, r := range issues {
		itemOf[r.IssueRef] = id
	}
	switch c.target.Tracker {
	case TrackerLinear:
		refs := make([]string, 0, len(issues))
		for _, r := range issues {
			refs = append(refs, r.IssueRef)
		}
		slices.Sort(refs)
		is, err := c.linear.Issues(ctx, refs)
		if err != nil {
			return out, linearErr(c.site, err)
		}
		users, err := c.linear.Users(ctx)
		if err != nil {
			return out, linearErr(c.site, err)
		}
		names := map[string]string{}
		for _, u := range users {
			names[u.ID] = firstNonEmpty(u.DisplayName, u.Name, u.Email)
		}
		seen := map[string]bool{}
		for _, i := range is {
			item, ok := itemOf[i.ID]
			if !ok {
				continue
			}
			seen[item] = true
			out.State[item] = &TrackerState{State: i.State.Name, StateType: i.State.Type, Assignee: names[i.AssigneeID],
				Delegate: names[i.DelegateID]}
			for _, r := range i.Blocks {
				if blocked, ok := itemOf[r.Blocked]; ok && !slices.Contains(out.Blockers[blocked], item) {
					out.Blockers[blocked] = append(out.Blockers[blocked], item)
				}
			}
		}
		for item := range issues {
			if !seen[item] {
				out.Missing = append(out.Missing, item)
			}
		}
	case TrackerGitHub:
		for item, r := range issues {
			repo, number, _ := ghRef(r)
			is, err := c.gh.GetIssue(ctx, repo, number)
			if err != nil {
				return out, err
			}
			st := &TrackerState{State: "Open", StateType: "open"}
			switch {
			case is.State == "closed" && is.StateReason == "not_planned":
				st.State, st.StateType = "Closed as not planned", "canceled"
			case is.State == "closed":
				st.State, st.StateType = "Closed", "completed"
			case is.HasLabel(inProgressLabel):
				st.State, st.StateType = "In progress", "started"
			}
			for _, as := range is.Assignees {
				if as.Type == "Bot" {
					st.Delegate = as.Login
				} else if st.Assignee == "" {
					st.Assignee = as.Login
				}
			}
			out.State[item] = st
			blockers, err := c.gh.BlockedBy(ctx, repo, number)
			if err != nil {
				return out, err
			}
			for _, b := range blockers {
				if blocker, ok := itemOf[strconv.FormatInt(b.ID, 10)]; ok && !slices.Contains(out.Blockers[item], blocker) {
					out.Blockers[item] = append(out.Blockers[item], blocker)
				}
			}
		}
	}
	for k := range out.Blockers {
		slices.Sort(out.Blockers[k])
	}
	slices.Sort(out.Missing)
	return out, nil
}

// takeRead sets the body from a tracker read: each pushed item's state, and its dependencies
// on pushed items as the tracker holds them. A dependency on an unpushed item stays: the next
// push writes it.
func takeRead(b *Body, rows []pgdb.BreakdownIssue, r trackerRead, at time.Time) {
	issues := rowsByItem(rows)
	for i := range b.Items {
		it := &b.Items[i]
		if _, ok := issues[it.ID]; !ok {
			continue
		}
		it.Tracker = r.State[it.ID]
		deps := slices.DeleteFunc(slices.Clone(it.DependsOn), func(d string) bool { _, pushed := issues[d]; return pushed })
		for _, blocker := range r.Blockers[it.ID] {
			if b.item(blocker) != nil && !slices.Contains(deps, blocker) {
				deps = append(deps, blocker)
			}
		}
		it.DependsOn = nonNil(deps)
	}
	b.TrackerReadAt = at.UTC().Format(time.RFC3339)
}

// ReadTracker reads the pushed issues back from the tracker into the breakdown.
func (a *API) ReadTracker(ctx context.Context, docID uuid.UUID) (View, error) {
	q := a.DB.Queries()
	v, err := a.view(ctx, q, docID)
	if err != nil {
		return View{}, err
	}
	if len(v.Issues) == 0 || v.Body.Target == nil {
		return v, nil
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		return View{}, err
	}
	r, err := c.read(ctx, v.Issues)
	if err != nil {
		return View{}, err
	}
	if _, err := a.edit(ctx, v.Bundle.ID, 0, func(s *Stored, q store.Querier) error {
		rows, err := q.ListBreakdownIssues(ctx, s.Row.ID)
		if err != nil {
			return err
		}
		takeRead(&s.Body, rows, r, a.now())
		return nil
	}); err != nil {
		return View{}, err
	}
	return a.view(ctx, q, docID)
}

// ReadBreakdownTracker reads the pushed issues back from the tracker.
func (a *API) ReadBreakdownTracker(ctx context.Context, req api.ReadBreakdownTrackerRequestObject) (api.ReadBreakdownTrackerResponseObject, error) {
	v, err := a.ReadTracker(ctx, req.DocId)
	if err != nil {
		return nil, err
	}
	return api.ReadBreakdownTracker200JSONResponse(a.ToAPI(ctx, v)), nil
}

// waitsFor are the items it waits for: its dependencies whose issue is not done.
func waitsFor(b Body, it Item) []string {
	out := []string{}
	for _, d := range it.DependsOn {
		dep := b.item(d)
		if dep == nil || dep.Canceled {
			continue
		}
		if dep.Tracker.done() {
			continue
		}
		out = append(out, d)
	}
	return out
}
