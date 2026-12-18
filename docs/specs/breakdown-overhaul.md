# Breakdown overhaul

Amends docs/specs/breakdown.md: the tracker push, the size rules, the screen and the Jira path.

## What it does
A breakdown goes to Linear through its GraphQL API, or to GitHub Issues through the REST API, never through MCP. In Linear, one breakdown is one project: epics are project milestones, and each work item is an issue in the team that owns its repo. Each work item is one agent session, so a breakdown is lean: few items, each a vertical slice with quoted criteria and suggested labels. The breakdown screen is a list and a detail pane, shows when each item can start, and shows a change summary before anything is created. After the push, Linear or GitHub owns the dependencies, and an agent session takes the next ready item with `take_work_item`.

## Decisions
- An admin adds a Linear site per Linear workspace: a pasted API key, a default team, a repo → team map, the site labels. — The GraphQL schema is published; the MCP tool shapes are guesses.
- The person picks the site in the change summary, and the bundle remembers it. One site shows no choice. — Different Linear workspaces keep different settings.
- A breakdown with 2 or more items is one Linear project: new, named after the doc, or an existing one picked in the summary. One epic gives no milestone. One item gives one issue with no project. — Linear tracks roadmap work in projects.
- Each item's team comes from its repo through the site's map; an unmapped repo goes to the default team, and the summary flags it. — One Linear team is one factoree product.
- The issue body names the item's repo by its full name. — Factoree target rule one routes on it.
- One item is the largest vertical slice one agent session builds and one person reviews. The proposal splits only for a dependency or another team, and merges items in one section with no dependency between them. — Every item costs a session and a review; parallel items in one area conflict.
- The profile's `breakdown:` section sets an item count range per size (defaults: feature 1–3, app 3–10, initiative 8–25). A SHOULD finding names a breakdown outside it and proposes the merge or split. It replaces the trace ID limit. — A count is checkable by code; a trace ID is not a unit of work.
- The MUST check `breakdown.one-repo` becomes one team per item for Linear and one repo per item for GitHub. — Factoree builds repos of one product in one change set.
- The proposal suggests labels per item from the team's existing labels, each with a quote from the doc. Code rejects a quote that does not match once. — Factoree risk caps read labels; nothing the doc does not say.
- The person removes a suggestion or adds any existing team label; a removal survives an update. Site labels are locked. A single-select group allows one label. Speccy creates no label except a missing site label. — Linear owns its label admin.
- Code computes when each item can start from the dependency graph: "Starts now" or "After i3". — The model never decides an order code can derive.
- Speccy writes a dependency as `issueRelationCreate` type `blocks`. After the push, Speccy reads the relations between pushed issues from the tracker, a change in Speccy writes at once, and the cycle check runs on the combined graph. — Factoree acts on Linear's relations.
- A build report never writes a relation. A person answers the blocked report and adds the dependency. — An agent claim is not evidence.
- Speccy stores client UUIDs before `issueBatchCreate`, then creates the relations. A retry creates no duplicate. A concurrent push gets 409. — Bugs 1–3: timeouts and double submits duplicated issues.
- The push delegates items to their agent at once. Epics never get a delegate. — Factoree holds a blocked item until its blockers close.
- After a new doc version, a sync rewrites the description of each pushed issue not started, and comments on each started issue with the changed criteria. A pushed item whose trace IDs all left the doc reads "Removed from the doc", and the sync offers to cancel it. — An issue must not drift from the spec, and text must not change under a working agent.
- GitHub: each item is an issue in its own repo. Each epic is a parent issue in the doc's first implemented-by repo, with cross-repo sub-issues. Labels, dependency sync and the change summary work as in Linear. — The item's repo is where a GitHub agent builds.
- `take_work_item(bundle)` over MCP and `speccy work take <bundle>` return one ready item with its build packet: blockers closed, not started, no agent delegate. Speccy moves it to the team's first `started` state (GitHub: an `in progress` label) and assigns the caller. A lock in the store gives two callers two items. — Parallel sessions need a claim where factoree looks.
- Each row has "Copy prompt", one line a session runs. — Starting a session needs no typing.
- The screen: one summary line, a list grouped by milestone (title, team, start, one state chip), and a detail pane with inline edits and no dialogs. "Create in Linear" opens a change summary: project, milestones, issues per team, relations, labels, delegates. After the push the same summary shows what a sync changes. — List surfaces follow one row shape; a person sees what gets created first.
- Jira push goes. The export gives one Jira CSV with Issue Id, Parent and Blocks columns, which Jira resolves within one import. — No Jira site tests the MCP path; a second CSV would need the issue keys Jira assigns.
- `get_work_item` returns the criteria stored at the pinned version. "Add" on a coverage finding copies the definition quote. Update has its own acknowledge control. A failed push reloads the breakdown. — Bugs 6–9.
- The admin MCP connection no longer serves push; MCP connections stay for fetch. — One write path per tracker.

## Out
- A Linear OAuth app. Jira push in any form.
- Creating, renaming or deleting labels, teams or projects in Speccy beyond the decisions above.
- A build report that edits Linear.
- Onboarding outside the breakdown.

## How I know it works
- A Linear site with a test key lists its teams and labels in Admin. Two sites show a site choice in the summary.
- A Build Ready app-size SDD over two repos in two teams proposes 3–10 items. The push creates one project, one milestone per epic, issues in both teams, the blocking relations and the quoted labels. Each body names its repo.
- Kill the server during the push, then push again. Linear holds each issue once.
- Add a dependency in Speccy after the push: Linear shows it. Remove a relation in Linear: Speccy shows it gone.
- Two `speccy work take` calls at once return two different ready items, both started and assigned in Linear.
- An item delegated to factoree that another item blocks waits in factoree until the blocker merges.
- Edit the doc: unstarted issues get the new criteria; a started issue gets a comment.
- The same breakdown pushed to GitHub creates issues in each item's repo, with cross-repo sub-issues and `blocked_by`.
- The Jira export imports in one pass with parents and Blocks links.
- `just verify` passes.
