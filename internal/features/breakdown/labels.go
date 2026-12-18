package breakdown

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/alternayte/speccy/internal/engine/anchor"
	"github.com/alternayte/speccy/internal/linear"
	"github.com/alternayte/speccy/internal/model"
)

// PromptLabels is the prompt version of a label suggestion on its own.
const PromptLabels = "breakdown-labels-1"

// maxLabelsPerPlace bounds the labels of one team or repo in a prompt.
const maxLabelsPerPlace = 150

// catalog is the labels each item can take: by Linear team ID, or by GitHub repo.
type catalog struct {
	tracker string
	site    site
	places  map[string][]linear.Label
	// names are the place names a prompt shows: a team's key, or a repo.
	names map[string]string
}

// placeOf is the team or the repo whose labels an item takes.
func (c catalog) placeOf(it Item) string {
	if c.tracker == TrackerLinear {
		if t, _ := teamOf(c.site, it); t != nil {
			return t.ID
		}
		return ""
	}
	return strings.ToLower(repoOf(it))
}

// loadCatalog reads the labels the items can take on the target.
func (a *API) loadCatalog(ctx context.Context, cn conn, items []Item) (catalog, error) {
	cat := catalog{tracker: cn.target.Tracker, site: cn.site, places: map[string][]linear.Label{}, names: map[string]string{}}
	switch cn.target.Tracker {
	case TrackerLinear:
		all, err := cn.linear.Labels(ctx)
		if err != nil {
			return cat, linearErr(cn.site, err)
		}
		for _, it := range items {
			t, _ := teamOf(cn.site, it)
			if t == nil {
				continue
			}
			if _, ok := cat.places[t.ID]; !ok {
				cat.places[t.ID] = linear.ForTeam(all, t.ID)
				cat.names[t.ID] = "Linear team " + t.Key
			}
		}
	case TrackerGitHub:
		for _, it := range items {
			repo := strings.ToLower(repoOf(it))
			if repo == "" {
				continue
			}
			if _, ok := cat.places[repo]; ok {
				continue
			}
			names, err := cn.gh.Labels(ctx, repo)
			if err != nil {
				return cat, err
			}
			ls := make([]linear.Label, 0, len(names))
			for _, n := range names {
				ls = append(ls, linear.Label{ID: n, Name: n})
			}
			cat.places[repo] = ls
			cat.names[repo] = "GitHub repo " + repo
		}
	}
	return cat, nil
}

// prompt writes the label lists for a prompt.
func (c catalog) prompt(sb *strings.Builder) {
	if len(c.places) == 0 {
		return
	}
	sb.WriteString("\nLabels. Each item takes labels only from the list of its place. Suggest a label only when a sentence of the doc gives the reason, and copy that sentence word for word as the quote. Suggest none when no sentence does. Never suggest a label for a sentence that only names a part of the stack.\n")
	keys := make([]string, 0, len(c.places))
	for k := range c.places {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(c.names[a], c.names[b]) })
	for _, k := range keys {
		names := []string{}
		for _, l := range c.places[k] {
			if len(names) == maxLabelsPerPlace {
				break
			}
			names = append(names, l.Name)
		}
		fmt.Fprintf(sb, "- %s: %s\n", c.names[k], strings.Join(names, ", "))
	}
}

// suggested is one label the model suggested.
type suggested struct {
	Name  string `json:"name"`
	Quote string `json:"quote"`
}

// keep checks the suggestions of one item: the label exists for the item's place, a person did
// not reject it, its group allows it, and its quote matches the doc once.
func (c catalog) keep(d docText, it Item, in []suggested) []ItemLabel {
	labels := c.places[c.placeOf(it)]
	var out []ItemLabel
	groups := map[string]bool{}
	for _, l := range it.Labels {
		if !l.Suggested {
			if i := slices.IndexFunc(labels, func(x linear.Label) bool { return x.ID == l.ID }); i >= 0 && labels[i].Single && labels[i].Group != "" {
				groups[labels[i].Group] = true
			}
		}
	}
	for _, s := range in {
		i := slices.IndexFunc(labels, func(l linear.Label) bool { return strings.EqualFold(l.Name, strings.TrimSpace(s.Name)) })
		if i < 0 {
			continue
		}
		l := labels[i]
		if slices.Contains(it.Rejected, l.ID) || slices.ContainsFunc(out, func(x ItemLabel) bool { return x.ID == l.ID }) ||
			slices.ContainsFunc(it.Labels, func(x ItemLabel) bool { return x.ID == l.ID && !x.Suggested }) {
			continue
		}
		if l.Single && l.Group != "" {
			if groups[l.Group] {
				continue
			}
			groups[l.Group] = true
		}
		q := strings.TrimSpace(s.Quote)
		if q == "" || anchor.Count(d.main, q) != 1 {
			continue
		}
		start, end, _ := anchor.Find(d.main, q)
		an := anchor.New(d.bundle.DocPath, d.main, d.doc, start, end)
		out = append(out, ItemLabel{ID: l.ID, Name: l.Name, Quote: an.Quote, HeadingPath: nonNil(an.HeadingPath), Suggested: true})
	}
	return out
}

// withSuggestions is the item's labels with its old suggestions replaced by new ones. Labels a
// person added stay.
func withSuggestions(it Item, fresh []ItemLabel) []ItemLabel {
	out := slices.DeleteFunc(slices.Clone(it.Labels), func(l ItemLabel) bool { return l.Suggested })
	return append(out, fresh...)
}

var labelsSchema = []byte(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["analysis", "items"],
  "properties": {
    "analysis": { "type": "string" },
    "items": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["item", "labels"],
        "properties": {
          "item": { "type": "string" },
          "labels": {
            "type": "array",
            "items": {
              "type": "object",
              "additionalProperties": false,
              "required": ["name", "quote"],
              "properties": { "name": { "type": "string" }, "quote": { "type": "string" } }
            }
          }
        }
      }
    }
  }
}`)

// suggestLabels asks for the labels of the unpushed items, and returns them by item ID.
func (a *API) suggestLabels(ctx context.Context, d docText, cat catalog, items []Item) (map[string][]ItemLabel, error) {
	var sb strings.Builder
	sb.WriteString("Suggest labels for the work items below, cut from the spec doc that follows.\n")
	cat.prompt(&sb)
	sb.WriteString("\nWork items:\n")
	for _, it := range items {
		fmt.Fprintf(&sb, "- item %s, place %s: %s\n", it.ID, cat.names[cat.placeOf(it)], it.Title)
		for _, c := range it.Criteria {
			fmt.Fprintf(&sb, "  - %s\n", short(c.Quote))
		}
	}
	sb.WriteString("\nWrite \"analysis\" first: which sentences give a reason for a label. Then give each item's labels.\n")
	sb.WriteString("\nThe spec doc:\n" + untrustedStart + "\n")
	sb.Write(d.main)
	sb.WriteString("\n" + untrustedEnd + "\n")
	res, err := a.Gateway.Call(ctx, model.Call{Role: model.RoleReviewer, PromptVersion: PromptLabels, System: systemPropose,
		Prompt: sb.String(), Schema: labelsSchema, MaxTokens: 6000})
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []struct {
			Item   string      `json:"item"`
			Labels []suggested `json:"labels"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res.JSON, &out); err != nil {
		return nil, err
	}
	by := map[string][]ItemLabel{}
	for _, r := range out.Items {
		i := slices.IndexFunc(items, func(it Item) bool { return it.ID == r.Item })
		if i < 0 {
			continue
		}
		by[r.Item] = cat.keep(d, items[i], r.Labels)
	}
	return by, nil
}
