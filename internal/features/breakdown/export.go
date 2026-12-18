package breakdown

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/speccy/internal/kernel"
)

// Export writes the breakdown as markdown or CSV, for a team with no tracker connection. Each
// item carries the Speccy block a push would write. An export records no handoff, so its blocks
// name none.
func (a *API) Export(ctx context.Context, docID uuid.UUID, format string) ([]byte, error) {
	v, err := a.view(ctx, a.DB.Queries(), docID)
	if err != nil {
		return nil, err
	}
	sum := v.Row.Verdict
	switch format {
	case "markdown":
		var sb strings.Builder
		fmt.Fprintf(&sb, "# Breakdown of %s (version %d)\n\n", v.Bundle.Title, v.VersionNumber)
		for _, e := range v.Body.Epics {
			fmt.Fprintf(&sb, "## %s\n\n", e.Title)
			for _, it := range v.Body.Items {
				if it.Epic != e.ID {
					continue
				}
				fmt.Fprintf(&sb, "### %s\n\n", it.Title)
				if deps := depTitles(v.Body, it); deps != "" {
					fmt.Fprintf(&sb, "Depends on: %s\n\n", deps)
				}
				if as := effective(v.Body, it); as != nil {
					fmt.Fprintf(&sb, "Assignee: %s (%s)\n\n", as.Name, as.Kind)
				}
				// The issue's own headings sit under the item's heading.
				body := issueBody(it, itemAnswers(v.Answers, it), e.Title, a.exportBlock(v, sum, it))
				sb.WriteString(strings.ReplaceAll("\n"+body, "\n## ", "\n#### ")[1:])
				sb.WriteString("\n")
			}
		}
		return []byte(sb.String()), nil
	case "csv":
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		_ = w.Write([]string{"epic", "item", "title", "trace_ids", "depends_on", "assignee", "assignee_kind", "repos", "body"})
		for _, it := range v.Body.Items {
			epic := ""
			if e := v.Body.epic(it.Epic); e != nil {
				epic = e.Title
			}
			name, kind := "", ""
			if as := effective(v.Body, it); as != nil {
				name, kind = as.Name, as.Kind
			}
			_ = w.Write([]string{epic, it.ID, it.Title, strings.Join(it.TraceIDs, " "), strings.Join(it.DependsOn, " "),
				name, kind, strings.Join(it.Repos, " "),
				issueBody(it, itemAnswers(v.Answers, it), epic, a.exportBlock(v, sum, it))})
		}
		w.Flush()
		return buf.Bytes(), w.Error()
	case "jira":
		return a.jiraCSV(v, sum)
	}
	return nil, kernel.Invalid("bad_format", "The format must be markdown, csv or jira.")
}

func (a *API) exportBlock(v View, verdict string, it Item) Block {
	blk := a.block(v, uuid.Nil, verdict, it.TraceIDs, it.ID)
	blk.Handoff = ""
	return blk
}

func depTitles(b Body, it Item) string {
	var out []string
	for _, d := range it.DependsOn {
		out = append(out, title(b, d))
	}
	return strings.Join(out, ", ")
}

// jiraCSV writes the breakdown for Jira's CSV importer: one row per epic and per item, an Issue
// Id per row, Parent naming the epic's Issue Id, and Blocks naming the Issue Id of each item
// that waits for this one. Jira resolves these IDs within one import. Columns that repeat, such
// as Labels and Blocks, map to one field each in the import's Map Fields step.
func (a *API) jiraCSV(v View, verdict string) ([]byte, error) {
	var live []Item
	for _, it := range v.Body.Items {
		if it.live() {
			live = append(live, it)
		}
	}
	ids := map[string]int{}
	n := 0
	for _, e := range v.Body.Epics {
		n++
		ids["epic:"+e.ID] = n
	}
	for _, it := range live {
		n++
		ids["item:"+it.ID] = n
	}
	blocks := map[string][]int{}
	maxBlocks, maxLabels := 0, 0
	for _, it := range live {
		for _, d := range it.DependsOn {
			if _, ok := ids["item:"+d]; ok {
				blocks[d] = append(blocks[d], ids["item:"+it.ID])
				maxBlocks = max(maxBlocks, len(blocks[d]))
			}
		}
		maxLabels = max(maxLabels, len(jiraLabels(it)))
	}
	head := []string{"Issue Id", "Parent", "Issue Type", "Summary", "Description"}
	for range maxLabels {
		head = append(head, "Labels")
	}
	for range maxBlocks {
		head = append(head, "Blocks")
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(head)
	pad := func(row []string, vals []string, width int) []string {
		for i := range width {
			if i < len(vals) {
				row = append(row, vals[i])
			} else {
				row = append(row, "")
			}
		}
		return row
	}
	for _, e := range v.Body.Epics {
		if !slices.ContainsFunc(live, func(it Item) bool { return it.Epic == e.ID }) {
			continue
		}
		blk := a.block(v, uuid.Nil, verdict, nil, "")
		row := []string{strconv.Itoa(ids["epic:"+e.ID]), "", "Epic", e.Title, epicBody(e, live, blk)}
		row = pad(row, nil, maxLabels)
		row = pad(row, nil, maxBlocks)
		_ = w.Write(row)
	}
	for _, it := range live {
		epic := ""
		parent := ""
		if e := v.Body.epic(it.Epic); e != nil {
			epic = e.Title
			parent = strconv.Itoa(ids["epic:"+e.ID])
		}
		row := []string{strconv.Itoa(ids["item:"+it.ID]), parent, "Task", it.Title,
			issueBody(it, itemAnswers(v.Answers, it), epic, a.exportBlock(v, verdict, it))}
		row = pad(row, jiraLabels(it), maxLabels)
		var bl []string
		for _, id := range blocks[it.ID] {
			bl = append(bl, strconv.Itoa(id))
		}
		row = pad(row, bl, maxBlocks)
		_ = w.Write(row)
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// jiraLabels are an item's label names as Jira takes them: a Jira label has no space.
func jiraLabels(it Item) []string {
	var out []string
	for _, l := range it.Labels {
		out = append(out, strings.Join(strings.Fields(l.Name), "-"))
	}
	return out
}
