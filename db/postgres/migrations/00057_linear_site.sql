-- +goose Up
-- A Linear site: one Linear workspace that a breakdown push writes to through the GraphQL API,
-- with a pasted API key sealed with SPECCY_MASTER_KEY (docs/specs/breakdown-overhaul.md).
-- team_map maps a repo (owner/name) to a Linear team (id, key, name); site_labels are the label names every
-- pushed issue gets.
CREATE TABLE linear_site (
    id              uuid PRIMARY KEY,
    workspace_id    uuid NOT NULL REFERENCES workspace (id),
    org_id          text NOT NULL,
    name            text NOT NULL,
    url_key         text NOT NULL,
    key_encrypted   bytea NOT NULL,
    key_last4       text NOT NULL,
    default_team    jsonb NOT NULL DEFAULT '{}'::jsonb,
    team_map        jsonb NOT NULL DEFAULT '{}'::jsonb,
    site_labels     jsonb NOT NULL DEFAULT '[]'::jsonb,
    created_at      timestamp with time zone NOT NULL
);
CREATE UNIQUE INDEX linear_site_org ON linear_site (workspace_id, org_id);

-- A push holds the breakdown while it writes to the tracker, so a second push answers 409.
ALTER TABLE breakdown ADD COLUMN push_started_at timestamp with time zone;

-- What the issue says now: the criteria it quotes, the hash of its text, and its team.
ALTER TABLE breakdown_issue ADD COLUMN criteria jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE breakdown_issue ADD COLUMN body_hash text NOT NULL DEFAULT '';
ALTER TABLE breakdown_issue ADD COLUMN team_id text NOT NULL DEFAULT '';

-- A work item an agent session took. A claim older than ten minutes no longer holds: by then
-- the tracker shows the item as started.
CREATE TABLE breakdown_take (
    breakdown_id uuid NOT NULL REFERENCES breakdown (id) ON DELETE CASCADE,
    item_id      text NOT NULL,
    taken_by     text NOT NULL,
    taken_at     timestamp with time zone NOT NULL,
    PRIMARY KEY (breakdown_id, item_id)
);

-- A proposal job makes a breakdown, or suggests the labels of an existing one.
ALTER TABLE breakdown_proposal ADD COLUMN kind text NOT NULL DEFAULT 'breakdown' CHECK (kind IN ('breakdown', 'labels'));

-- +goose Down
ALTER TABLE breakdown_proposal DROP COLUMN kind;
DROP TABLE breakdown_take;
ALTER TABLE breakdown_issue DROP COLUMN team_id;
ALTER TABLE breakdown_issue DROP COLUMN body_hash;
ALTER TABLE breakdown_issue DROP COLUMN criteria;
ALTER TABLE breakdown DROP COLUMN push_started_at;
DROP TABLE linear_site;
