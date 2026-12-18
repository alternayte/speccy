-- +goose Up
-- A Linear site: one Linear workspace that a breakdown push writes to through the GraphQL API,
-- with a pasted API key sealed with the key of the state (docs/specs/breakdown-overhaul.md).
-- team_map maps a repo (owner/name) to a Linear team (id, key, name); site_labels are the label names every
-- pushed issue gets.
CREATE TABLE linear_site (
    id              UUIDTEXT PRIMARY KEY,
    workspace_id    UUIDTEXT NOT NULL REFERENCES workspace (id),
    org_id          TEXT NOT NULL,
    name            TEXT NOT NULL,
    url_key         TEXT NOT NULL,
    key_encrypted   BLOB NOT NULL,
    key_last4       TEXT NOT NULL,
    default_team    JSONTEXT NOT NULL DEFAULT '{}',
    team_map        JSONTEXT NOT NULL DEFAULT '{}',
    site_labels     JSONTEXT NOT NULL DEFAULT '[]',
    created_at      DATETIME NOT NULL
);
CREATE UNIQUE INDEX linear_site_org ON linear_site (workspace_id, org_id);

-- A push holds the breakdown while it writes to the tracker, so a second push answers 409.
ALTER TABLE breakdown ADD COLUMN push_started_at DATETIME;

-- What the issue says now: the criteria it quotes, the hash of its text, and its team.
ALTER TABLE breakdown_issue ADD COLUMN criteria JSONTEXT NOT NULL DEFAULT '[]';
ALTER TABLE breakdown_issue ADD COLUMN body_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE breakdown_issue ADD COLUMN team_id TEXT NOT NULL DEFAULT '';

-- A work item an agent session took. A claim older than ten minutes no longer holds: by then
-- the tracker shows the item as started.
CREATE TABLE breakdown_take (
    breakdown_id UUIDTEXT NOT NULL REFERENCES breakdown (id) ON DELETE CASCADE,
    item_id      TEXT NOT NULL,
    taken_by     TEXT NOT NULL,
    taken_at     DATETIME NOT NULL,
    PRIMARY KEY (breakdown_id, item_id)
);

-- A proposal job makes a breakdown, or suggests the labels of an existing one.
ALTER TABLE breakdown_proposal ADD COLUMN kind TEXT NOT NULL DEFAULT 'breakdown' CHECK (kind IN ('breakdown', 'labels'));

-- +goose Down
ALTER TABLE breakdown_proposal DROP COLUMN kind;
DROP TABLE breakdown_take;
ALTER TABLE breakdown_issue DROP COLUMN team_id;
ALTER TABLE breakdown_issue DROP COLUMN body_hash;
ALTER TABLE breakdown_issue DROP COLUMN criteria;
ALTER TABLE breakdown DROP COLUMN push_started_at;
DROP TABLE linear_site;
