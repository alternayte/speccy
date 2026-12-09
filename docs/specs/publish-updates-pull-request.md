# Publish updates the pull request

Issue: #189.

## What it does
When the doc's last Speccy pull request is open, Publish adds a commit to its branch, and the GitHub control says "Update pull request #N". "Open a new pull request" stays beside it. When the branch has commits that Speccy did not make, such as an accepted review suggestion, Speccy merges them into the draft first, line by line, and then pushes. When the same lines changed on both sides, Publish stops, names the file and the lines, and offers a new pull request. When the pull request is merged or closed, Publish opens a new one, as it does now.

## Decisions
- `POST /docs/{docId}/publish` takes an optional `new_pull_request` boolean, false by default — Speccy follows one pull request for each doc, so a number or a branch field adds nothing.
- The doc's `source_ref` keeps `pr_branch`, `pr_head` (the SHA Speccy last pushed) and `pr_version_id` (the version Speccy last pushed) next to `pr_url` and `pr_number` — no migration; every place that clears `pr_url` clears them too.
- Before an update, Publish reads pull request #N. A merged or closed pull request, or a ref with no `pr_branch` (published before this change), opens a new pull request — the issue asks for this.
- When the branch head is `pr_head`, the new commit holds the files that changed from `pr_version_id` to the current version, on the branch head's tree, with the branch head as its parent.
- When the branch head differs from `pr_head`, Speccy reads each file of the bundle at the branch head, and merges it three ways: base is the file at `pr_version_id`, one side is the branch, the other is the draft. A file only one side changed takes that side. A deleted file on one side with no change on the other is deleted.
- A clean merge records a new version with the message "Merged the commits of pull request #N" and created_by `GitHubUser`, then pushes as above — accepted suggestions reach Speccy, and the reviews read them.
- Lines changed differently on both sides are a conflict. Publish answers 409 `pr_conflict` with the file and the line range of each conflict in the base, records no version, and pushes nothing. "Open a new pull request" stays available — Speccy never writes conflict markers into a spec doc.
- The merge is our own diff3 over the line diffs of `github.com/sergi/go-diff`, which Speccy already uses — no new dependency. It sits in `internal/engine/merge3`.
- The branch update is a fast-forward (`PATCH git/refs` with `force: false`). GitHub refuses any other update, so a push that races a reviewer's commit fails with `publish_failed`, and the next Publish merges that commit.
- Publish with no change since `pr_version_id` and a branch head equal to `pr_head` refuses with `no_new_changes`.
- After an update, Speccy changes the pull request body to name the newest version and the changed files.
- The commit message is the Publish message, or "Update <title>", as now.
- The doc's GitHub state carries `pr_number` when Publish can add a commit to that pull request. The control then shows "Update pull request #N" as the primary action and "Open a new pull request" as the second. Otherwise it shows "Open a pull request", as now — the state does not ask GitHub on each read, so a pull request closed on GitHub shows "Update" until the next Publish opens a new one.
- A carried file is never written back, on update as on a new pull request.

## Out
- Publish from a pull request source.
- Rebasing the branch when the source branch moved; GitHub shows any conflict.
- A conflict editor in Speccy.
- A change to who may publish.

## How I know it works
- Edit a GitHub doc and Publish: pull request #N opens. Edit again and select "Update pull request #N": #N gets a second commit, and no new pull request opens.
- Accept a review suggestion on #N on GitHub. Edit another section in Speccy and update: the doc's history shows "Merged the commits of pull request #N", the draft holds the suggestion, and #N gets one commit with both changes.
- Accept a suggestion on a line, then change the same line in Speccy and update: Publish shows the file and lines of the conflict and pushes nothing. "Open a new pull request" opens a new one.
- Close #N without a merge, edit, and Publish: a new pull request opens.
- Update twice with no edit between: the second answers `no_new_changes`.
