-- name: GetBreakdown :one
SELECT * FROM breakdown WHERE workspace_id = sqlc.arg(workspace_id) AND spec_doc_id = sqlc.arg(spec_doc_id);

-- name: GetBreakdownByID :one
SELECT * FROM breakdown WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: InsertBreakdown :exec
INSERT INTO breakdown (id, workspace_id, spec_doc_id, version_id, verdict, acknowledged, revision, body, created_by,
                       created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(spec_doc_id), sqlc.arg(version_id), sqlc.arg(verdict),
        sqlc.arg(acknowledged), 1, sqlc.arg(body), sqlc.arg(created_by), sqlc.arg(created_at), sqlc.arg(created_at));

-- name: UpdateBreakdown :execrows
-- The edit applies only when the caller read the newest revision.
UPDATE breakdown
SET version_id = sqlc.arg(version_id), verdict = sqlc.arg(verdict), acknowledged = sqlc.arg(acknowledged),
    body = sqlc.arg(body), revision = revision + 1, updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(based_on);

-- name: DeleteBreakdownOfSpecDoc :exec
DELETE FROM breakdown WHERE spec_doc_id = sqlc.arg(spec_doc_id);

-- name: InsertBreakdownIssue :exec
INSERT INTO breakdown_issue (id, workspace_id, spec_doc_id, breakdown_id, kind, item_id, tracker, issue_key, issue_url,
                             issue_ref, version_id, handoff_id, trace_ids, pushed_by, created_at, criteria, body_hash, team_id)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(spec_doc_id), sqlc.arg(breakdown_id), sqlc.arg(kind),
        sqlc.arg(item_id), sqlc.arg(tracker), sqlc.arg(issue_key), sqlc.arg(issue_url), sqlc.arg(issue_ref),
        sqlc.arg(version_id), sqlc.arg(handoff_id), sqlc.arg(trace_ids), sqlc.arg(pushed_by), sqlc.arg(created_at),
        sqlc.arg(criteria), sqlc.arg(body_hash), sqlc.arg(team_id));

-- name: ListBreakdownIssues :many
SELECT * FROM breakdown_issue WHERE breakdown_id = sqlc.arg(breakdown_id) ORDER BY created_at, item_id;

-- name: FindBreakdownIssue :many
-- A work item by its issue key or URL, across the workspace.
SELECT * FROM breakdown_issue
WHERE workspace_id = sqlc.arg(workspace_id) AND (issue_key = sqlc.arg(ref) OR issue_url = sqlc.arg(ref));

-- name: DeleteBreakdownIssuesOfSpecDoc :exec
DELETE FROM breakdown_issue WHERE spec_doc_id = sqlc.arg(spec_doc_id);

-- name: ListBreakdownIssuesOfSpecDoc :many
SELECT * FROM breakdown_issue WHERE spec_doc_id = sqlc.arg(spec_doc_id) ORDER BY created_at, item_id;

-- name: InsertBreakdownProposal :exec
INSERT INTO breakdown_proposal (id, workspace_id, spec_doc_id, status, acknowledged, created_by, created_at, kind)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(spec_doc_id), 'queued', sqlc.arg(acknowledged), sqlc.arg(created_by), sqlc.arg(created_at), sqlc.arg(kind));

-- name: GetBreakdownProposal :one
SELECT * FROM breakdown_proposal WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: LatestBreakdownProposal :one
SELECT * FROM breakdown_proposal WHERE workspace_id = sqlc.arg(workspace_id) AND spec_doc_id = sqlc.arg(spec_doc_id)
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: StartBreakdownProposal :exec
UPDATE breakdown_proposal SET status = 'running' WHERE id = sqlc.arg(id) AND status IN ('queued', 'running');

-- name: FinishBreakdownProposal :exec
UPDATE breakdown_proposal SET status = sqlc.arg(status), error = sqlc.arg(error), finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id);

-- name: DeleteBreakdownProposalsBefore :exec
DELETE FROM breakdown_proposal WHERE workspace_id = sqlc.arg(workspace_id) AND created_at < sqlc.arg(before);

-- name: LockBreakdownPush :execrows
-- A push holds the breakdown; a hold older than cutoff is from a push that died.
UPDATE breakdown SET push_started_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND (push_started_at IS NULL OR push_started_at < sqlc.arg(cutoff));

-- name: UnlockBreakdownPush :exec
UPDATE breakdown SET push_started_at = NULL WHERE id = sqlc.arg(id);

-- name: UpdateBreakdownIssueText :exec
-- A sync rewrote the issue's text from a newer doc version.
UPDATE breakdown_issue SET criteria = sqlc.arg(criteria), body_hash = sqlc.arg(body_hash), version_id = sqlc.arg(version_id),
    trace_ids = sqlc.arg(trace_ids)
WHERE id = sqlc.arg(id);

-- name: ExpireBreakdownTake :exec
-- A claim older than cutoff no longer holds the item.
DELETE FROM breakdown_take WHERE breakdown_id = sqlc.arg(breakdown_id) AND item_id = sqlc.arg(item_id) AND taken_at < sqlc.arg(cutoff);

-- name: TakeBreakdownItem :execrows
-- A claim succeeds when no claim holds the item.
INSERT INTO breakdown_take (breakdown_id, item_id, taken_by, taken_at)
VALUES (sqlc.arg(breakdown_id), sqlc.arg(item_id), sqlc.arg(taken_by), sqlc.arg(taken_at))
ON CONFLICT (breakdown_id, item_id) DO NOTHING;

-- name: ListBreakdownTakes :many
SELECT * FROM breakdown_take WHERE breakdown_id = sqlc.arg(breakdown_id) AND taken_at >= sqlc.arg(since);

-- name: ListLinearSites :many
SELECT * FROM linear_site WHERE workspace_id = sqlc.arg(workspace_id) ORDER BY name, id;

-- name: GetLinearSite :one
SELECT * FROM linear_site WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: InsertLinearSite :exec
INSERT INTO linear_site (id, workspace_id, org_id, name, url_key, key_encrypted, key_last4, default_team, team_map,
                         site_labels, created_at)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(org_id), sqlc.arg(name), sqlc.arg(url_key), sqlc.arg(key_encrypted),
        sqlc.arg(key_last4), sqlc.arg(default_team), sqlc.arg(team_map), sqlc.arg(site_labels), sqlc.arg(created_at));

-- name: UpdateLinearSite :exec
UPDATE linear_site SET name = sqlc.arg(name), url_key = sqlc.arg(url_key), key_encrypted = sqlc.arg(key_encrypted),
    key_last4 = sqlc.arg(key_last4), default_team = sqlc.arg(default_team), team_map = sqlc.arg(team_map),
    site_labels = sqlc.arg(site_labels)
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: DeleteLinearSite :exec
DELETE FROM linear_site WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);
