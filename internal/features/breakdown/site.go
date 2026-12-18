package breakdown

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/speccy/db/dbtype"
	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/linear"
)

// TeamRef names one Linear team.
type TeamRef struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

// site is one Linear site with its settings read.
type site struct {
	Row     pgdb.LinearSite
	Default *TeamRef
	// TeamMap maps a repo, as owner/name in lower case, to its team.
	TeamMap map[string]TeamRef
	Labels  []string
}

func siteOf(r pgdb.LinearSite) site {
	s := site{Row: r, TeamMap: map[string]TeamRef{}, Labels: []string{}}
	var d TeamRef
	if json.Unmarshal(r.DefaultTeam, &d) == nil && d.ID != "" {
		s.Default = &d
	}
	_ = json.Unmarshal(r.TeamMap, &s.TeamMap)
	_ = json.Unmarshal(r.SiteLabels, &s.Labels)
	return s
}

// teamFor is the team of a repo through the site's map, else the default team. mapped is false
// when the default team decided.
func (s site) teamFor(repo string) (team *TeamRef, mapped bool) {
	if t, ok := s.TeamMap[strings.ToLower(repo)]; ok {
		return &t, true
	}
	return s.Default, false
}

func (a *API) loadSite(ctx context.Context, id uuid.UUID) (site, error) {
	r, err := a.DB.Queries().GetLinearSite(ctx, pgdb.GetLinearSiteParams{WorkspaceID: a.Workspace, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return site{}, kernel.NotFound("no_linear_site", "No Linear site has the ID %s. An admin adds one in Admin → Linear.", id)
	}
	if err != nil {
		return site{}, err
	}
	return siteOf(r), nil
}

func (a *API) sites(ctx context.Context) ([]site, error) {
	rows, err := a.DB.Queries().ListLinearSites(ctx, a.Workspace)
	if err != nil {
		return nil, err
	}
	out := make([]site, 0, len(rows))
	for _, r := range rows {
		out = append(out, siteOf(r))
	}
	return out, nil
}

// client opens the site's API key.
func (a *API) client(s site) (*linear.Client, error) {
	if a.Sealer == nil {
		return nil, kernel.Invalid("no_sealer", "Speccy has no key to open the Linear API key with.")
	}
	key, err := a.Sealer.Open(s.Row.KeyEncrypted)
	if err != nil {
		return nil, kernel.Invalid("linear_key_unreadable",
			"Speccy cannot open the API key of the Linear site %s. An admin pastes it again in Admin → Linear.", s.Row.Name)
	}
	return linear.New(string(key), a.LinearURL), nil
}

// linearErr turns an error of the Linear API into a sentence for a person.
func linearErr(s site, err error) error {
	if errors.Is(err, linear.ErrUnauthorized) {
		return kernel.Invalid("linear_unauthorized",
			"Linear refused the API key of the site %s. An admin pastes a new key in Admin → Linear.", s.Row.Name)
	}
	if _, ok := kernel.AsError(err); ok {
		return err
	}
	return kernel.Invalid("linear_failed", "Linear refused the call: %s.", strings.TrimSuffix(err.Error(), "."))
}

func siteAPI(s site) api.LinearSite {
	out := api.LinearSite{Id: s.Row.ID, Name: s.Row.Name, UrlKey: s.Row.UrlKey, KeyLast4: s.Row.KeyLast4,
		TeamMap: []struct {
			Repo string      `json:"repo"`
			Team api.TeamRef `json:"team"`
		}{}, SiteLabels: s.Labels, CreatedAt: s.Row.CreatedAt.UTC()}
	if s.Default != nil {
		out.DefaultTeam = &api.TeamRef{Id: s.Default.ID, Key: s.Default.Key, Name: s.Default.Name}
	}
	repos := make([]string, 0, len(s.TeamMap))
	for r := range s.TeamMap {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	for _, r := range repos {
		t := s.TeamMap[r]
		out.TeamMap = append(out.TeamMap, struct {
			Repo string      `json:"repo"`
			Team api.TeamRef `json:"team"`
		}{Repo: r, Team: api.TeamRef{Id: t.ID, Key: t.Key, Name: t.Name}})
	}
	return out
}

// ListLinearSites lists the Linear sites.
func (a *API) ListLinearSites(ctx context.Context, _ api.ListLinearSitesRequestObject) (api.ListLinearSitesResponseObject, error) {
	ss, err := a.sites(ctx)
	if err != nil {
		return nil, err
	}
	out := api.ListLinearSites200JSONResponse{Items: []api.LinearSite{}}
	for _, s := range ss {
		out.Items = append(out.Items, siteAPI(s))
	}
	return out, nil
}

// CreateLinearSite adds a site from a pasted API key, after Linear accepted it.
func (a *API) CreateLinearSite(ctx context.Context, req api.CreateLinearSiteRequestObject) (api.CreateLinearSiteResponseObject, error) {
	s, err := a.saveSite(ctx, *req.Body, nil)
	if err != nil {
		return nil, err
	}
	return api.CreateLinearSite201JSONResponse(siteAPI(s)), nil
}

// UpdateLinearSite changes a site. An API key left out keeps the stored one.
func (a *API) UpdateLinearSite(ctx context.Context, req api.UpdateLinearSiteRequestObject) (api.UpdateLinearSiteResponseObject, error) {
	cur, err := a.loadSite(ctx, req.SiteId)
	if err != nil {
		return nil, err
	}
	s, err := a.saveSite(ctx, *req.Body, &cur)
	if err != nil {
		return nil, err
	}
	return api.UpdateLinearSite200JSONResponse(siteAPI(s)), nil
}

// DeleteLinearSite deletes a site.
func (a *API) DeleteLinearSite(ctx context.Context, req api.DeleteLinearSiteRequestObject) (api.DeleteLinearSiteResponseObject, error) {
	if _, err := a.loadSite(ctx, req.SiteId); err != nil {
		return nil, err
	}
	if err := a.DB.Queries().DeleteLinearSite(ctx, pgdb.DeleteLinearSiteParams{WorkspaceID: a.Workspace, ID: req.SiteId}); err != nil {
		return nil, err
	}
	return api.DeleteLinearSite204Response{}, nil
}

// ListLinearSiteTeams reads a site's teams and workspace labels from Linear.
func (a *API) ListLinearSiteTeams(ctx context.Context, req api.ListLinearSiteTeamsRequestObject) (api.ListLinearSiteTeamsResponseObject, error) {
	s, err := a.loadSite(ctx, req.SiteId)
	if err != nil {
		return nil, err
	}
	c, err := a.client(s)
	if err != nil {
		return nil, err
	}
	teams, err := c.Teams(ctx)
	if err != nil {
		return nil, linearErr(s, err)
	}
	labels, err := c.Labels(ctx)
	if err != nil {
		return nil, linearErr(s, err)
	}
	out := api.ListLinearSiteTeams200JSONResponse{Teams: []api.TeamRef{}, Labels: []string{}}
	for _, t := range teams {
		out.Teams = append(out.Teams, api.TeamRef{Id: t.ID, Key: t.Key, Name: t.Name})
	}
	for _, l := range labels {
		if l.TeamID == "" && !slices.Contains(out.Labels, l.Name) {
			out.Labels = append(out.Labels, l.Name)
		}
	}
	return out, nil
}

// saveSite checks the key with Linear, resolves the team IDs to teams, and stores the site.
func (a *API) saveSite(ctx context.Context, in api.LinearSiteInput, cur *site) (site, error) {
	key := strings.TrimSpace(deref(in.ApiKey))
	if cur == nil && key == "" {
		return site{}, kernel.Invalid("no_api_key", "Paste a personal API key of the Linear workspace. Linear makes one in Settings → Security & access.")
	}
	var c *linear.Client
	sealed, last4 := []byte(nil), ""
	if key != "" {
		c = linear.New(key, a.LinearURL)
		if a.Sealer == nil {
			return site{}, kernel.Invalid("no_sealer", "Speccy has no key to seal the Linear API key with.")
		}
		var err error
		if sealed, err = a.Sealer.Seal([]byte(key)); err != nil {
			return site{}, err
		}
		last4 = kernel.Last4(key)
	} else {
		var err error
		if c, err = a.client(*cur); err != nil {
			return site{}, err
		}
		sealed, last4 = cur.Row.KeyEncrypted, cur.Row.KeyLast4
	}
	_, org, err := c.Viewer(ctx)
	if errors.Is(err, linear.ErrUnauthorized) {
		return site{}, kernel.Invalid("linear_unauthorized", "Linear refused the API key. Paste a personal API key of the workspace.")
	}
	if err != nil {
		return site{}, kernel.Invalid("linear_failed", "Speccy could not read the workspace of the key: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	if cur != nil && org.ID != cur.Row.OrgID {
		return site{}, kernel.Invalid("other_workspace",
			"The key belongs to the Linear workspace %s, not %s. Add a new site for it.", org.Name, cur.Row.Name)
	}
	teams, err := c.Teams(ctx)
	if err != nil {
		return site{}, kernel.Invalid("linear_failed", "Speccy could not read the teams: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	byID := map[string]TeamRef{}
	for _, t := range teams {
		byID[t.ID] = TeamRef{ID: t.ID, Key: t.Key, Name: t.Name}
	}
	team := func(id string) (TeamRef, error) {
		t, ok := byID[id]
		if !ok {
			return TeamRef{}, kernel.Invalid("no_team", "The Linear workspace %s has no team with the ID %s.", org.Name, id)
		}
		return t, nil
	}
	var def any = map[string]any{}
	switch {
	case in.DefaultTeamId != nil && *in.DefaultTeamId != "":
		t, err := team(*in.DefaultTeamId)
		if err != nil {
			return site{}, err
		}
		def = t
	case in.DefaultTeamId == nil && cur != nil && cur.Default != nil:
		def = *cur.Default
	case len(teams) == 1:
		def = byID[teams[0].ID]
	}
	tm := map[string]TeamRef{}
	if in.TeamMap != nil {
		for _, m := range *in.TeamMap {
			repo := strings.ToLower(strings.Trim(strings.TrimSpace(m.Repo), "/"))
			if strings.Count(repo, "/") != 1 {
				return site{}, kernel.Invalid("bad_repo", "Name the repo %q as owner/name.", m.Repo)
			}
			t, err := team(m.TeamId)
			if err != nil {
				return site{}, err
			}
			tm[repo] = t
		}
	} else if cur != nil {
		tm = cur.TeamMap
	}
	labels := []string{}
	if in.SiteLabels != nil {
		for _, l := range *in.SiteLabels {
			if l = strings.TrimSpace(l); l != "" && !slices.Contains(labels, l) {
				labels = append(labels, l)
			}
		}
	} else if cur != nil {
		labels = cur.Labels
	}
	defJSON, _ := json.Marshal(def)
	mapJSON, _ := json.Marshal(tm)
	labelsJSON, _ := json.Marshal(labels)
	q := a.DB.Queries()
	id := kernel.NewID()
	if cur == nil {
		err = q.InsertLinearSite(ctx, pgdb.InsertLinearSiteParams{ID: id, WorkspaceID: a.Workspace, OrgID: org.ID, Name: org.Name,
			UrlKey: org.URLKey, KeyEncrypted: sealed, KeyLast4: last4, DefaultTeam: dbtype.JSON(defJSON), TeamMap: dbtype.JSON(mapJSON),
			SiteLabels: dbtype.JSON(labelsJSON), CreatedAt: a.now()})
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique") || err != nil && strings.Contains(err.Error(), "duplicate key") {
			return site{}, kernel.Conflict("site_exists", "A Linear site for the workspace %s exists. Change its key there.", org.Name)
		}
	} else {
		id = cur.Row.ID
		err = q.UpdateLinearSite(ctx, pgdb.UpdateLinearSiteParams{ID: id, WorkspaceID: a.Workspace, Name: org.Name, UrlKey: org.URLKey,
			KeyEncrypted: sealed, KeyLast4: last4, DefaultTeam: dbtype.JSON(defJSON), TeamMap: dbtype.JSON(mapJSON),
			SiteLabels: dbtype.JSON(labelsJSON)})
	}
	if err != nil {
		return site{}, err
	}
	return a.loadSite(ctx, id)
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
