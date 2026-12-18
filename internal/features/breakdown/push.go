package breakdown

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/features/handoff"
	"github.com/alternayte/speccy/internal/features/review"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/linear"
	"github.com/alternayte/speccy/internal/store"
)

// HandoffLabel is the label of the handoff a push records.
const HandoffLabel = "breakdown"

// pushAnyway says how to push a breakdown of a doc that is not Build Ready.
const pushAnyway = "push it anyway with speccy breakdown push --acknowledged, or with acknowledged: true in the API."

// pushHold is how long a push holds the breakdown. A hold older than this is from a push that
// died, and the next push takes it over.
const pushHold = 10 * time.Minute

// Created is one issue a push created.
type Created struct {
	Kind, ID, Title, Key, URL string
}

// PushResult is what one push did.
type PushResult struct {
	Handoff uuid.UUID
	Created []Created
	Done    []string
	View    View
}

// pusher applies one plan.
type pusher struct {
	a       *API
	p       plan
	v       View
	ack     bool
	verdict string
	h       pgdb.Handoff
	// inserted is true once the handoff row exists.
	inserted bool
	rows     map[string]pgdb.BreakdownIssue
	out      PushResult
	// project is the Linear project the issues join, empty for none.
	project, projectURL, projectName string
	// canceled are the items whose issue the push canceled.
	canceled []string
	noted    []string
	// epics wait for the first item: a handoff exists only once an issue does, and a retry
	// finds a milestone or a parent issue by its fixed ID or its Speccy block.
	epics []func(context.Context) error
}

// Push applies the change summary: it creates the project, the milestones, the issues and the
// relations, rewrites the text of unstarted issues after a new doc version, comments on started
// ones, and cancels the removed items the caller names. It holds the breakdown while it writes,
// so a second push answers 409. Each issue is recorded as it is created, and Linear issues have
// fixed IDs, so a push that fails half way creates only the rest when it runs again.
func (a *API) Push(ctx context.Context, docID uuid.UUID, basedOn int64, cancel []string, ack bool) (PushResult, error) {
	q := a.DB.Queries()
	v, err := a.view(ctx, q, docID)
	if err != nil {
		return PushResult{}, err
	}
	if v.Row.Revision != basedOn {
		return PushResult{}, kernel.Conflict("breakdown_changed",
			"Someone changed this breakdown after you read it (revision %d, you read %d). Read it again, then push.",
			v.Row.Revision, basedOn)
	}
	sum, _, err := review.Summary(ctx, q, v.Bundle)
	if err != nil {
		return PushResult{}, err
	}
	verdict := handoff.VerdictOf(sum)
	if err := handoff.Allow(verdict, sum, ack, pushAnyway); err != nil {
		return PushResult{}, err
	}
	now := a.now()
	n, err := q.LockBreakdownPush(ctx, pgdb.LockBreakdownPushParams{ID: v.Row.ID, Now: nullTime(now), Cutoff: nullTime(now.Add(-pushHold))})
	if err != nil {
		return PushResult{}, err
	}
	if n == 0 {
		return PushResult{}, kernel.Conflict("push_running", "Another push of this breakdown is running. Wait for it to end, then read the breakdown again.")
	}
	defer func() { _ = q.UnlockBreakdownPush(context.WithoutCancel(ctx), v.Row.ID) }()
	p, err := a.makePlan(ctx, v)
	if err != nil {
		return PushResult{}, err
	}
	if len(p.Blocking) > 0 {
		return PushResult{}, kernel.Conflict("push_blocked", "%s", strings.Join(p.Blocking, " "))
	}
	for _, id := range cancel {
		if !slices.ContainsFunc(p.Cancels, func(c planChange) bool { return c.Item.ID == id }) {
			return PushResult{}, kernel.Invalid("bad_cancel", "Item %s is not a pushed item that left the doc, so the push cannot cancel it.", id)
		}
	}
	p.Cancels = slices.DeleteFunc(p.Cancels, func(c planChange) bool { return !slices.Contains(cancel, c.Item.ID) })
	if p.nothing() {
		return PushResult{View: v}, nil
	}
	w := &pusher{a: a, p: p, v: v, ack: ack, verdict: verdict, rows: rowsByItem(v.Issues),
		h: pgdb.Handoff{ID: kernel.NewID(), WorkspaceID: a.Workspace, SpecDocID: v.Bundle.ID, VersionID: v.Row.VersionID,
			Verdict: verdict, Acknowledged: ack && verdict != "build_ready", Label: HandoffLabel,
			TakenBy: kernel.ActorFrom(ctx).UserID, CreatedAt: now},
		project: v.Body.Target.ProjectID, projectURL: v.Body.Target.ProjectURL, projectName: v.Body.Target.ProjectName}
	w.out.Handoff = uuid.Nil
	var runErr error
	switch p.c.target.Tracker {
	case TrackerLinear:
		runErr = w.linear(ctx)
	case TrackerGitHub:
		runErr = w.github(ctx)
	}
	// What the push did is kept also when a later step failed: the tracker holds it.
	if err := w.save(ctx); err != nil {
		return PushResult{}, err
	}
	if runErr != nil {
		return PushResult{}, w.failed(runErr)
	}
	if w.out.View, err = a.view(ctx, q, docID); err != nil {
		return PushResult{}, err
	}
	return w.out, nil
}

func nullTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: true} }

func urlQuery(s string) string { return url.QueryEscape(s) }

// failed is the error of a push that stopped part way.
func (w *pusher) failed(err error) error {
	msg := strings.TrimSuffix(detail(err), ".")
	if len(w.out.Done) == 0 {
		return kernel.Invalid("push_failed", "The tracker refused the push: %s.", msg)
	}
	return kernel.Invalid("push_failed",
		"The tracker refused the push part way: %s. Speccy keeps what it did (%s). Push again to do the rest.",
		msg, strings.Join(w.out.Done, "; "))
}

func (w *pusher) done(format string, args ...any) {
	w.out.Done = append(w.out.Done, fmt.Sprintf(format, args...))
}

// record stores one created issue, and the handoff with the first one.
func (w *pusher) record(ctx context.Context, kind, id, title string, traceIDs []string, criteria []Criterion, hash, team string, key, url, ref string) error {
	q := w.a.DB.Queries()
	if kind == "epic" && !w.inserted {
		w.epics = append(w.epics, func(ctx context.Context) error {
			return w.record(ctx, kind, id, title, traceIDs, criteria, hash, team, key, url, ref)
		})
		return nil
	}
	if !w.inserted {
		if err := q.InsertHandoff(ctx, pgdb.InsertHandoffParams(w.h)); err != nil {
			return err
		}
		w.inserted = true
		w.out.Handoff = w.h.ID
		for _, rec := range w.epics {
			if err := rec(ctx); err != nil {
				return err
			}
		}
		w.epics = nil
	}
	ids, _ := json.Marshal(nonNil(traceIDs))
	crit, _ := json.Marshal(nonNil(criteria))
	row := pgdb.InsertBreakdownIssueParams{
		ID: kernel.NewID(), WorkspaceID: w.a.Workspace, SpecDocID: w.v.Bundle.ID, BreakdownID: w.v.Row.ID, Kind: kind,
		ItemID: id, Tracker: w.p.c.target.Tracker, IssueKey: key, IssueUrl: url, IssueRef: ref, VersionID: w.v.Row.VersionID,
		HandoffID: w.h.ID, TraceIds: ids, PushedBy: kernel.ActorFrom(ctx).UserID, CreatedAt: w.a.now(),
		Criteria: crit, BodyHash: hash, TeamID: team,
	}
	if err := q.InsertBreakdownIssue(ctx, row); err != nil {
		return err
	}
	if kind == "item" {
		w.rows[id] = pgdb.BreakdownIssue{ID: row.ID, ItemID: id, Kind: kind, IssueKey: key, IssueUrl: url, IssueRef: ref,
			VersionID: row.VersionID, TeamID: team, Criteria: row.Criteria}
	}
	w.out.Created = append(w.out.Created, Created{Kind: kind, ID: id, Title: title, Key: key, URL: url})
	return nil
}

// save keeps on the breakdown what the push did: the project, the canceled items and the
// versions it commented about.
func (w *pusher) save(ctx context.Context) error {
	_, err := w.a.edit(ctx, w.v.Bundle.ID, 0, func(s *Stored, _ store.Querier) error {
		if s.Body.Target != nil && w.project != "" {
			s.Body.Target.ProjectID, s.Body.Target.ProjectURL, s.Body.Target.ProjectName = w.project, w.projectURL, w.projectName
		}
		for i := range s.Body.Items {
			it := &s.Body.Items[i]
			if slices.Contains(w.canceled, it.ID) {
				it.Canceled = true
			}
			if slices.Contains(w.noted, it.ID) {
				ver := s.Row.VersionID
				it.Noted = &ver
			}
		}
		return nil
	})
	return err
}

// linear applies the plan to a Linear site.
func (w *pusher) linear(ctx context.Context) error {
	c, p, v := w.p.c.linear, w.p, w.v
	s := w.p.c.site
	fail := func(err error) error { return linearErr(s, err) }
	// Site labels the workspace lacks are created first, so every issue can take them.
	labelIDs := map[string]string{}
	for _, l := range p.labels {
		if l.TeamID == "" {
			labelIDs[strings.ToLower(l.Name)] = l.ID
		}
	}
	for _, name := range p.SiteLabels {
		l, err := c.CreateLabel(ctx, name)
		if err != nil {
			return fail(err)
		}
		labelIDs[strings.ToLower(name)] = l.ID
		w.done("created the site label %s", name)
	}
	if len(p.Issues) > 0 && len(s.Labels) > 0 && len(p.labels) == 0 && len(p.SiteLabels) == 0 {
		all, err := c.Labels(ctx)
		if err != nil {
			return fail(err)
		}
		for _, l := range all {
			if l.TeamID == "" {
				labelIDs[strings.ToLower(l.Name)] = l.ID
			}
		}
	}
	teams := []string{}
	for _, pi := range p.Issues {
		if pi.Team != nil && !slices.Contains(teams, pi.Team.ID) {
			teams = append(teams, pi.Team.ID)
		}
	}
	// The project: a new one with a fixed ID, or the one the person picked, which must hold
	// every team of the new issues.
	if !p.NoProject && len(p.Issues) > 0 {
		if w.project == "" {
			id := clientID(v.Row.ID, "project")
			pr, ok, err := c.GetProject(ctx, id)
			if err != nil {
				return fail(err)
			}
			if !ok {
				desc := fmt.Sprintf("From the spec %s, version %d.", v.Bundle.Title, v.VersionNumber)
				if pr, err = c.CreateProject(ctx, id, v.Bundle.Title, desc, teams); err != nil {
					return fail(err)
				}
				w.done("created the project %s", pr.Name)
			}
			w.project, w.projectURL, w.projectName = pr.ID, pr.URL, pr.Name
			teams = mergeTeams(pr.TeamIDs, teams)
			if len(teams) > len(pr.TeamIDs) {
				if err := c.SetProjectTeams(ctx, pr.ID, teams); err != nil {
					return fail(err)
				}
			}
		} else {
			pr, ok, err := c.GetProject(ctx, w.project)
			if err != nil {
				return fail(err)
			}
			if !ok {
				return fmt.Errorf("the project %s no longer exists in Linear. Choose another project", w.projectName)
			}
			w.projectURL, w.projectName = pr.URL, pr.Name
			if all := mergeTeams(pr.TeamIDs, teams); len(all) > len(pr.TeamIDs) {
				if err := c.SetProjectTeams(ctx, pr.ID, all); err != nil {
					return fail(err)
				}
			}
		}
	}
	// Milestones, one per epic, with fixed IDs.
	milestones := map[string]string{}
	for _, is := range v.Issues {
		if is.Kind == "epic" {
			milestones[is.ItemID] = is.IssueRef
		}
	}
	if len(p.Epics) > 0 && w.project != "" {
		existing, err := c.Milestones(ctx, w.project)
		if err != nil {
			return fail(err)
		}
		made := 0
		for i, e := range p.Epics {
			id := clientID(v.Row.ID, "milestone:"+e.ID)
			if !slices.ContainsFunc(existing, func(m linear.Milestone) bool { return m.ID == id }) {
				if _, err := c.CreateMilestone(ctx, id, w.project, e.Title, float64(i+1)); err != nil {
					return fail(err)
				}
				made++
			}
			if err := w.record(ctx, "epic", e.ID, e.Title, nil, nil, "", "", e.Title, w.projectURL, id); err != nil {
				return err
			}
			milestones[e.ID] = id
		}
		if made > 0 {
			w.done("created %d milestone%s", made, plural(made))
		}
	}
	// Issues, in batches that Linear creates all or none. An issue a timed-out push created
	// already has its fixed ID, so it is recorded and not created again.
	created := 0
	for start := 0; start < len(p.Issues); start += linear.BatchSize {
		batch := p.Issues[start:min(len(p.Issues), start+linear.BatchSize)]
		ids := make([]string, len(batch))
		for i, pi := range batch {
			ids[i] = clientID(v.Row.ID, "item:"+pi.Item.ID)
		}
		found, err := c.Issues(ctx, ids)
		if err != nil {
			return fail(err)
		}
		byID := map[string]linear.Issue{}
		for _, is := range found {
			byID[is.ID] = is
		}
		var in []linear.IssueInput
		texts := map[string][2]string{}
		for i, pi := range batch {
			body, hash := w.a.itemText(v, w.h.ID, w.verdict, pi.Item)
			texts[ids[i]] = [2]string{body, hash}
			if _, ok := byID[ids[i]]; ok {
				continue
			}
			ii := linear.IssueInput{ID: ids[i], TeamID: pi.Team.ID, Title: pi.Item.Title, Description: body, ProjectID: w.project}
			if m, ok := milestones[pi.Epic]; ok && p.Grouped {
				ii.MilestoneID = m
			}
			for _, name := range s.Labels {
				if id, ok := labelIDs[strings.ToLower(name)]; ok && !slices.Contains(ii.LabelIDs, id) {
					ii.LabelIDs = append(ii.LabelIDs, id)
				}
			}
			for _, l := range pi.Item.Labels {
				if !slices.Contains(ii.LabelIDs, l.ID) {
					ii.LabelIDs = append(ii.LabelIDs, l.ID)
				}
			}
			if as := effective(v.Body, pi.Item); as != nil {
				// An agent becomes the delegate, which starts its agent session. A person is the
				// assignee.
				if as.Kind == "agent" {
					ii.DelegateID = as.ID
				} else {
					ii.AssigneeID = as.ID
				}
			}
			in = append(in, ii)
		}
		made, err := c.CreateIssues(ctx, in)
		if err != nil {
			return fail(err)
		}
		for _, is := range made {
			byID[is.ID] = is
		}
		for i, pi := range batch {
			is, ok := byID[ids[i]]
			if !ok {
				return fmt.Errorf("the Linear API did not create the issue of %q", pi.Item.Title)
			}
			if err := w.record(ctx, "item", pi.Item.ID, pi.Item.Title, pi.Item.TraceIDs, pi.Item.Criteria, texts[ids[i]][1],
				pi.Team.ID, is.Identifier, is.URL, is.ID); err != nil {
				return err
			}
		}
		created += len(made)
	}
	if created > 0 {
		w.done("created %d issue%s", created, plural(created))
	}
	return w.after(ctx)
}

// github applies the plan to GitHub Issues.
func (w *pusher) github(ctx context.Context) error {
	c, p, v := w.p.c.gh, w.p, w.v
	// Issues a timed-out push created are found by their Speccy block, so they are recorded and
	// not created again.
	byItem := map[string]githubIssue{}
	repos := []string{}
	for _, pi := range p.Issues {
		if !slices.Contains(repos, pi.Repo) {
			repos = append(repos, pi.Repo)
		}
	}
	if len(p.Epics) > 0 && !slices.Contains(repos, p.ParentRepo) {
		repos = append(repos, p.ParentRepo)
	}
	for _, repo := range repos {
		list, err := c.IssuesSince(ctx, repo, v.Row.CreatedAt)
		if err != nil {
			return err
		}
		for _, is := range list {
			if blk, ok := ParseBlock(is.Body); ok && blk.Bundle == v.Bundle.Slug {
				byItem[workItemID(blk.WorkItem, blk.Kind)] = is
			}
		}
	}
	parents := map[string]githubIssue{}
	for _, is := range v.Issues {
		if is.Kind == "epic" {
			_, n, id := ghRef(is)
			parents[is.ItemID] = githubIssue{Number: n, ID: id}
		}
	}
	made := 0
	for _, e := range p.Epics {
		is, ok := byItem["epic:"+e.ID]
		if !ok {
			blk := w.a.block(v, w.h.ID, w.verdict, nil, "")
			blk.Kind = "epic:" + e.ID
			created, err := c.CreateIssue(ctx, p.ParentRepo, e.Title, epicBody(e, v.Body.Items, blk), nil, nil)
			if err != nil {
				return err
			}
			is = githubIssue{Number: created.Number, ID: created.ID, URL: created.URL}
			made++
		}
		if err := w.record(ctx, "epic", e.ID, e.Title, nil, nil, "", "", fmt.Sprintf("%s#%d", p.ParentRepo, is.Number), is.URL,
			strconv.FormatInt(is.ID, 10)); err != nil {
			return err
		}
		parents[e.ID] = is
	}
	if made > 0 {
		w.done("created %d parent issue%s", made, plural(made))
	}
	created := 0
	for _, pi := range p.Issues {
		body, hash := w.a.itemText(v, w.h.ID, w.verdict, pi.Item)
		is, ok := byItem["item:"+pi.Item.ID]
		if !ok {
			var as []string
			if who := effective(v.Body, pi.Item); who != nil {
				as = []string{who.ID}
			}
			var labels []string
			for _, l := range pi.Item.Labels {
				labels = append(labels, l.Name)
			}
			made, err := c.CreateIssue(ctx, pi.Repo, pi.Item.Title, body, as, labels)
			if err != nil {
				return err
			}
			is = githubIssue{Number: made.Number, ID: made.ID, URL: made.URL}
			created++
		}
		if err := w.record(ctx, "item", pi.Item.ID, pi.Item.Title, pi.Item.TraceIDs, pi.Item.Criteria, hash, "",
			fmt.Sprintf("%s#%d", pi.Repo, is.Number), is.URL, strconv.FormatInt(is.ID, 10)); err != nil {
			return err
		}
		if parent, ok := parents[pi.Item.Epic]; ok && p.Grouped {
			if err := c.AddSubIssue(ctx, p.ParentRepo, parent.Number, is.ID); err != nil && !alreadySub(err) {
				return err
			}
		}
	}
	if created > 0 {
		w.done("created %d issue%s", created, plural(created))
	}
	return w.after(ctx)
}

// alreadySub reports whether GitHub refused a sub-issue because it is one already.
func alreadySub(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "already") || strings.Contains(s, "duplicate")
}

// workItemID reads the item a Speccy block names: kind holds "epic:<id>" for an epic, and an
// item's block has its work item URL, which ends in item=<id>.
func workItemID(workItem, kind string) string {
	if kind != "" {
		return kind
	}
	if _, id, ok := strings.Cut(workItem, "item="); ok {
		return "item:" + id
	}
	return ""
}

// after makes the relations, rewrites, comments and cancels, the same on both trackers.
func (w *pusher) after(ctx context.Context) error {
	c, p, v := w.p.c, w.p, w.v
	rels := 0
	for _, r := range p.Relations {
		blocker, ok1 := w.rows[r[0]]
		blocked, ok2 := w.rows[r[1]]
		if !ok1 || !ok2 {
			continue
		}
		if err := c.block(ctx, blocker, blocked); err != nil {
			return err
		}
		rels++
	}
	if rels > 0 {
		w.done("added %d blocking relation%s", rels, plural(rels))
	}
	q := w.a.DB.Queries()
	for _, ch := range p.Rewrites {
		body, hash := w.a.itemText(v, ch.Row.HandoffID, w.verdict, ch.Item)
		if err := c.setText(ctx, ch.Row, body); err != nil {
			return err
		}
		ids, _ := json.Marshal(nonNil(ch.Item.TraceIDs))
		crit, _ := json.Marshal(nonNil(ch.Item.Criteria))
		if err := q.UpdateBreakdownIssueText(ctx, pgdb.UpdateBreakdownIssueTextParams{ID: ch.Row.ID, Criteria: crit,
			BodyHash: hash, VersionID: v.Row.VersionID, TraceIds: ids}); err != nil {
			return err
		}
	}
	if n := len(p.Rewrites); n > 0 {
		w.done("rewrote %d unstarted issue%s from version %d", n, plural(n), v.VersionNumber)
	}
	for _, ch := range p.Comments {
		var sb strings.Builder
		fmt.Fprintf(&sb, "The spec changed in version %d. Speccy did not change this issue, because work on it has started.\n\n", v.VersionNumber)
		for _, line := range ch.Changed {
			fmt.Fprintf(&sb, "- %s\n", line)
		}
		blk := w.a.block(v, ch.Row.HandoffID, w.verdict, ch.Item.TraceIDs, ch.Item.ID)
		fmt.Fprintf(&sb, "\nRead the spec at version %d: %s\n", v.VersionNumber, blk.Doc)
		if err := c.comment(ctx, ch.Row, sb.String()); err != nil {
			return err
		}
		w.noted = append(w.noted, ch.Item.ID)
	}
	if n := len(p.Comments); n > 0 {
		w.done("commented on %d started issue%s", n, plural(n))
	}
	for _, ch := range p.Cancels {
		if err := c.cancel(ctx, ch.Row); err != nil {
			return err
		}
		w.canceled = append(w.canceled, ch.Item.ID)
	}
	if n := len(p.Cancels); n > 0 {
		w.done("canceled %d issue%s that left the doc", n, plural(n))
	}
	return nil
}

// setText replaces an issue's text.
func (c conn) setText(ctx context.Context, row pgdb.BreakdownIssue, body string) error {
	switch c.target.Tracker {
	case TrackerLinear:
		if err := c.linear.UpdateIssue(ctx, row.IssueRef, linear.IssueUpdate{Description: &body}); err != nil {
			return linearErr(c.site, err)
		}
	case TrackerGitHub:
		repo, n, _ := ghRef(row)
		return c.gh.UpdateIssue(ctx, repo, n, map[string]any{"body": body})
	}
	return nil
}

// comment adds a comment to an issue.
func (c conn) comment(ctx context.Context, row pgdb.BreakdownIssue, body string) error {
	switch c.target.Tracker {
	case TrackerLinear:
		if err := c.linear.Comment(ctx, row.IssueRef, body); err != nil {
			return linearErr(c.site, err)
		}
	case TrackerGitHub:
		repo, n, _ := ghRef(row)
		return c.gh.CreateIssueComment(ctx, repo, n, body)
	}
	return nil
}

// cancel moves an issue to its team's first canceled state, or closes it as not planned.
func (c conn) cancel(ctx context.Context, row pgdb.BreakdownIssue) error {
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
		st, ok := linear.FirstOfType(states, "canceled")
		if !ok {
			return fmt.Errorf("the team of %s has no canceled state", row.IssueKey)
		}
		if err := c.linear.UpdateIssue(ctx, row.IssueRef, linear.IssueUpdate{StateID: &st.ID}); err != nil {
			return linearErr(c.site, err)
		}
	case TrackerGitHub:
		repo, n, _ := ghRef(row)
		return c.gh.UpdateIssue(ctx, repo, n, map[string]any{"state": "closed", "state_reason": "not_planned"})
	}
	return nil
}

func mergeTeams(a, b []string) []string {
	out := slices.Clone(a)
	for _, t := range b {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// block is the Speccy block of one issue.
func (a *API) block(v View, handoffID uuid.UUID, verdict string, traceIDs []string, itemID string) Block {
	base := strings.TrimSuffix(a.BaseURL, "/")
	if base == "" {
		// Local mode serves the app on this address unless --addr moves it.
		base = "http://127.0.0.1:7878"
	}
	blk := Block{Bundle: v.Bundle.Slug, Version: v.VersionNumber, Handoff: handoffID.String(), Verdict: verdict,
		TraceIDs: nonNil(traceIDs),
		// The doc's text at the pinned version, which a person with access or a builder with a
		// token reads.
		Doc: fmt.Sprintf("%s/api/v1/docs/%s/files/content?path=%s&version=%s", base, v.Bundle.ID,
			urlQuery(v.Bundle.DocPath), v.Row.VersionID)}
	if handoffID == uuid.Nil {
		blk.Handoff = ""
	}
	if itemID != "" {
		blk.WorkItem = fmt.Sprintf("%s/docs/%s/breakdown?item=%s", base, v.Bundle.ID, urlQuery(itemID))
	}
	return blk
}

// pushOrder orders items so that each comes after the items it depends on, keeping the
// breakdown's order where the dependencies allow. A cycle is a MUST finding, so a push never
// sees one; an item in one keeps its place.
func pushOrder(items []Item) []Item {
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	done := map[string]bool{}
	visiting := map[string]bool{}
	var out []Item
	var visit func(it Item)
	visit = func(it Item) {
		if done[it.ID] || visiting[it.ID] {
			return
		}
		visiting[it.ID] = true
		for _, d := range it.DependsOn {
			if dep, ok := byID[d]; ok {
				visit(dep)
			}
		}
		visiting[it.ID] = false
		done[it.ID] = true
		out = append(out, it)
	}
	for _, it := range items {
		visit(it)
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func them(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}
