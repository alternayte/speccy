package breakdown

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/linear"
)

// takeHold is how long a claim holds an item. By then the tracker shows it as started.
const takeHold = 10 * time.Minute

// Take hands the caller one ready item: pushed, every blocker closed, not started, and no agent
// delegate. A claim in the store makes sure two callers get two items. Speccy moves the issue
// to started and assigns the caller, then answers the item's build packet.
func (a *API) Take(ctx context.Context, docID uuid.UUID) (api.WorkItemPacket, error) {
	v, err := a.ReadTracker(ctx, docID)
	if err != nil {
		return api.WorkItemPacket{}, err
	}
	if len(v.Issues) == 0 {
		return api.WorkItemPacket{}, kernel.Invalid("not_pushed", "The breakdown has no pushed item. Push it first: an item is taken from the tracker.")
	}
	q := a.DB.Queries()
	now := a.now()
	held, err := q.ListBreakdownTakes(ctx, pgdb.ListBreakdownTakesParams{BreakdownID: v.Row.ID, Since: now.Add(-takeHold)})
	if err != nil {
		return api.WorkItemPacket{}, err
	}
	taken := map[string]bool{}
	for _, t := range held {
		taken[t.ItemID] = true
	}
	rows := rowsByItem(v.Issues)
	var waiting, started, delegated int
	var ready []Item
	for _, it := range pushOrder(v.Body.Items) {
		if _, ok := rows[it.ID]; !ok || !it.live() {
			continue
		}
		switch {
		case !it.Tracker.notStarted():
			if !it.Tracker.done() {
				started++
			}
		case it.Tracker != nil && it.Tracker.Delegate != "":
			delegated++
		case len(waitsFor(v.Body, it)) > 0:
			waiting++
		case taken[it.ID]:
			started++
		default:
			ready = append(ready, it)
		}
	}
	c, err := a.open(ctx, v.Body.Target)
	if err != nil {
		return api.WorkItemPacket{}, err
	}
	actor := kernel.ActorFrom(ctx).UserID
	for _, it := range ready {
		if err := q.ExpireBreakdownTake(ctx, pgdb.ExpireBreakdownTakeParams{BreakdownID: v.Row.ID, ItemID: it.ID, Cutoff: now.Add(-takeHold)}); err != nil {
			return api.WorkItemPacket{}, err
		}
		n, err := q.TakeBreakdownItem(ctx, pgdb.TakeBreakdownItemParams{BreakdownID: v.Row.ID, ItemID: it.ID, TakenBy: actor, TakenAt: now})
		if err != nil {
			return api.WorkItemPacket{}, err
		}
		if n == 0 {
			continue // another caller took it a moment ago
		}
		if err := a.start(ctx, c, rows[it.ID]); err != nil {
			// The item is not started, so the claim goes.
			_ = q.ExpireBreakdownTake(context.WithoutCancel(ctx), pgdb.ExpireBreakdownTakeParams{BreakdownID: v.Row.ID, ItemID: it.ID,
				Cutoff: now.Add(time.Hour)})
			return api.WorkItemPacket{}, err
		}
		return a.WorkItem(ctx, v.Bundle.Slug+"/"+it.ID)
	}
	var why []string
	if waiting > 0 {
		why = append(why, fmt.Sprintf("%d wait%s for blockers", waiting, verbS(waiting)))
	}
	if started > 0 {
		why = append(why, fmt.Sprintf("%d %s started", started, isAre(started)))
	}
	if delegated > 0 {
		why = append(why, fmt.Sprintf("%d %s delegated to an agent", delegated, isAre(delegated)))
	}
	msg := "No pushed item is ready."
	if len(why) > 0 {
		msg = "No pushed item is ready: " + strings.Join(why, ", ") + "."
	}
	return api.WorkItemPacket{}, kernel.NotFound("no_ready_item", "%s", msg)
}

// start moves an issue to started and assigns the caller, as far as the tracker knows them.
func (a *API) start(ctx context.Context, c conn, row pgdb.BreakdownIssue) error {
	email := strings.ToLower(kernel.PersonByID(ctx, a.People, kernel.ActorFrom(ctx).UserID).Email)
	switch c.target.Tracker {
	case TrackerLinear:
		team := row.TeamID
		if team == "" {
			is, err := c.linear.Issues(ctx, []string{row.IssueRef})
			if err != nil || len(is) == 0 {
				return linearErr(c.site, fmt.Errorf("the Linear API has no issue %s", row.IssueKey))
			}
			team = is[0].TeamID
		}
		states, err := c.linear.States(ctx, team)
		if err != nil {
			return linearErr(c.site, err)
		}
		st, ok := linear.FirstOfType(states, "started")
		if !ok {
			return fmt.Errorf("the team of %s has no started state", row.IssueKey)
		}
		up := linear.IssueUpdate{StateID: &st.ID}
		if email != "" {
			users, err := c.linear.Users(ctx)
			if err != nil {
				return linearErr(c.site, err)
			}
			for _, u := range users {
				if strings.EqualFold(u.Email, email) && !u.App {
					id := u.ID
					up.AssigneeID = &id
				}
			}
		}
		if err := c.linear.UpdateIssue(ctx, row.IssueRef, up); err != nil {
			return linearErr(c.site, err)
		}
	case TrackerGitHub:
		repo, n, _ := ghRef(row)
		return c.gh.AddLabels(ctx, repo, n, []string{inProgressLabel})
	}
	return nil
}

func verbS(n int) string {
	if n == 1 {
		return "s"
	}
	return ""
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
