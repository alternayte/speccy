import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2, X } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { Input, Label } from "@/components/ui/input";
import { ErrorState, Loading } from "@/components/ui/states";
import type { LinearSite } from "@/lib/api";
import {
  createLinearSiteMutation,
  deleteLinearSiteMutation,
  listLinearSitesOptions,
  listLinearSitesQueryKey,
  listLinearSiteTeamsOptions,
  updateLinearSiteMutation,
} from "@/lib/api/@tanstack/react-query.gen";
import { problemMessage } from "@/lib/problem";
import { Section } from "./admin-page";

const select = "h-8 rounded-md border border-line-strong bg-surface px-2 text-sm text-ink";

// LinearSection lists the Linear sites: one for each Linear workspace a breakdown can go to
// (docs/specs/breakdown-overhaul.md).
export function LinearSection() {
  const sites = useQuery(listLinearSitesOptions());
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<LinearSite>();
  return (
    <Section
      title="Linear sites"
      action={
        <Button variant="primary" size="sm" icon={<Plus className="size-3.5" />} onClick={() => setAdding(true)}>
          Add a site
        </Button>
      }
    >
      {sites.isPending ? (
        <Loading />
      ) : sites.isError ? (
        <ErrorState message={problemMessage(sites.error)} />
      ) : sites.data.items.length === 0 ? (
        <p className="px-4 py-3 text-sm text-ink-2">
          No Linear site. Add one with a personal API key, and a breakdown can create its project and issues in that
          workspace.
        </p>
      ) : (
        <ul className="divide-y divide-line">
          {sites.data.items.map((s) => (
            <SiteRow key={s.id} site={s} onEdit={() => setEditing(s)} />
          ))}
        </ul>
      )}
      {adding ? (
        <SiteDialog
          onClose={() => setAdding(false)}
          onCreated={(s) => {
            setAdding(false);
            setEditing(s);
          }}
        />
      ) : null}
      {editing ? <SiteDialog site={editing} onClose={() => setEditing(undefined)} /> : null}
    </Section>
  );
}

function SiteRow({ site: s, onEdit }: { site: LinearSite; onEdit: () => void }) {
  const qc = useQueryClient();
  const del = useMutation({
    ...deleteLinearSiteMutation(),
    onSuccess: () => qc.invalidateQueries({ queryKey: listLinearSitesQueryKey() }),
  });
  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="font-medium">{s.name}</span>
        <span className="text-xs text-ink-2">
          {s.default_team ? `default team ${s.default_team.key}` : "no default team"}
          {s.team_map.length ? ` · ${s.team_map.length} repo${s.team_map.length === 1 ? "" : "s"} mapped` : ""}
          {s.site_labels.length ? ` · labels ${s.site_labels.join(", ")}` : ""}
        </span>
        <span className="font-mono text-xs text-ink-3">key …{s.key_last4}</span>
        <div className="ml-auto flex gap-1">
          <Button size="sm" onClick={onEdit}>
            Edit
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label={`Delete ${s.name}`}
            icon={<Trash2 className="size-3.5" />}
            onClick={() =>
              window.confirm(`Delete the Linear site ${s.name}? Breakdowns that went there keep their issue links.`) &&
              del.mutate({ path: { siteId: s.id } })
            }
          />
        </div>
      </div>
      {del.isError ? <ErrorState message={problemMessage(del.error)} /> : null}
    </li>
  );
}

// SiteDialog adds a site from a pasted key, or edits one: its default team, which team each repo
// belongs to, and the labels every pushed issue gets. A new site has no teams to show until
// Speccy read the key's workspace, so adding a site is the key alone.
function SiteDialog({
  site,
  onClose,
  onCreated,
}: {
  site?: LinearSite;
  onClose: () => void;
  onCreated?: (s: LinearSite) => void;
}) {
  const qc = useQueryClient();
  const [key, setKey] = useState("");
  const [team, setTeam] = useState(site?.default_team?.id ?? "");
  const [map, setMap] = useState(site?.team_map.map((m) => ({ repo: m.repo, team_id: m.team.id })) ?? []);
  const [labels, setLabels] = useState<string[]>(site?.site_labels ?? ["speccy"]);
  const [label, setLabel] = useState("");
  const teams = useQuery({ ...listLinearSiteTeamsOptions({ path: { siteId: site?.id ?? "" } }), enabled: !!site });
  const done = () => qc.invalidateQueries({ queryKey: listLinearSitesQueryKey() });
  const create = useMutation({
    ...createLinearSiteMutation(),
    onSuccess: (s) => {
      void done();
      onCreated?.(s);
    },
  });
  const update = useMutation({ ...updateLinearSiteMutation(), onSuccess: () => void done().then(onClose) });
  const error = create.error ?? update.error;
  const addLabel = (name: string) => {
    const n = name.trim();
    if (n && !labels.includes(n)) setLabels([...labels, n]);
    setLabel("");
  };
  if (!site) {
    return (
      <Dialog
        open
        onOpenChange={(o) => !o && onClose()}
        title="Add a Linear site"
        description="Paste a personal API key of the Linear workspace. Linear makes one in Settings → Security & access. Issues a push creates show as created by the key's owner."
      >
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            create.mutate({ body: { api_key: key.trim() } });
          }}
        >
          <div>
            <Label htmlFor="ls-key">API key</Label>
            <Input
              id="ls-key"
              type="password"
              autoComplete="off"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              placeholder="lin_api_…"
            />
            <p className="mt-1 text-xs text-ink-3">
              Speccy reads the workspace's name and teams with it, then seals it.
            </p>
          </div>
          {error ? <ErrorState message={problemMessage(error)} /> : null}
          <div className="flex justify-end gap-2">
            <Button onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="primary" disabled={create.isPending || !key.trim()}>
              {create.isPending ? "Reading the workspace" : "Add"}
            </Button>
          </div>
        </form>
      </Dialog>
    );
  }
  const teamList = teams.data?.teams ?? [];
  const workspaceLabels = (teams.data?.labels ?? []).filter((l) => !labels.includes(l));
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Linear site ${site.name}`}
      description="Each work item goes to the team of its repo. An item whose repo maps to no team goes to the default team."
    >
      <form
        className="space-y-5"
        onSubmit={(e) => {
          e.preventDefault();
          update.mutate({
            path: { siteId: site.id },
            body: {
              ...(key.trim() ? { api_key: key.trim() } : {}),
              default_team_id: team,
              team_map: map.filter((m) => m.repo.trim() && m.team_id),
              site_labels: labels,
            },
          });
        }}
      >
        {teams.isPending ? <Loading label="Reading the teams" /> : null}
        {teams.isError ? <ErrorState message={problemMessage(teams.error)} /> : null}
        <div>
          <Label htmlFor="ls-team">Default team</Label>
          <select id="ls-team" className={`${select} w-full`} value={team} onChange={(e) => setTeam(e.target.value)}>
            <option value="">None</option>
            {teamList.map((t) => (
              <option key={t.id} value={t.id}>
                {t.key} · {t.name}
              </option>
            ))}
          </select>
        </div>
        <fieldset>
          <legend className="text-sm font-medium text-ink">Repos</legend>
          <p className="text-xs text-ink-3">A repo as owner/name, and the team that builds it.</p>
          <ul className="mt-2 space-y-2">
            {map.map((m, i) => (
              <li key={i} className="flex gap-2">
                <Input
                  aria-label="Repo"
                  className="min-w-0 flex-1"
                  value={m.repo}
                  placeholder="acme/payments"
                  onChange={(e) => setMap(map.map((x, j) => (j === i ? { ...x, repo: e.target.value } : x)))}
                />
                <select
                  aria-label={`Team of ${m.repo || "the repo"}`}
                  className={select}
                  value={m.team_id}
                  onChange={(e) => setMap(map.map((x, j) => (j === i ? { ...x, team_id: e.target.value } : x)))}
                >
                  <option value="">Team</option>
                  {teamList.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.key}
                    </option>
                  ))}
                </select>
                <Button
                  variant="ghost"
                  size="sm"
                  aria-label={`Remove ${m.repo || "the row"}`}
                  icon={<X className="size-3.5" />}
                  onClick={() => setMap(map.filter((_, j) => j !== i))}
                />
              </li>
            ))}
          </ul>
          <Button
            size="sm"
            className="mt-2"
            icon={<Plus className="size-3.5" />}
            onClick={() => setMap([...map, { repo: "", team_id: "" }])}
          >
            Add a repo
          </Button>
        </fieldset>
        <fieldset>
          <legend className="text-sm font-medium text-ink">Site labels</legend>
          <p className="text-xs text-ink-3">
            Every pushed issue gets these, so a team finds Speccy's issues. A push creates a missing one.
          </p>
          <div className="mt-2 flex flex-wrap gap-1.5">
            {labels.map((l) => (
              <span
                key={l}
                className="inline-flex items-center gap-1 rounded-full border border-line px-2 py-0.5 text-xs"
              >
                {l}
                <button
                  type="button"
                  aria-label={`Remove ${l}`}
                  className="text-ink-3 hover:text-ink"
                  onClick={() => setLabels(labels.filter((x) => x !== l))}
                >
                  <X className="size-3" />
                </button>
              </span>
            ))}
          </div>
          <div className="mt-2 flex gap-2">
            <Input
              aria-label="New site label"
              list="ls-workspace-labels"
              className="min-w-0 flex-1"
              value={label}
              placeholder="A workspace label"
              onChange={(e) => setLabel(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  addLabel(label);
                }
              }}
            />
            <datalist id="ls-workspace-labels">
              {workspaceLabels.map((l) => (
                <option key={l} value={l} />
              ))}
            </datalist>
            <Button size="sm" disabled={!label.trim()} onClick={() => addLabel(label)}>
              Add
            </Button>
          </div>
        </fieldset>
        <div>
          <Label htmlFor="ls-newkey">New API key (optional)</Label>
          <Input
            id="ls-newkey"
            type="password"
            autoComplete="off"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            placeholder={`Stored, ends in ${site.key_last4}`}
          />
        </div>
        {error ? <ErrorState message={problemMessage(error)} /> : null}
        <div className="flex justify-end gap-2">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" disabled={update.isPending}>
            {update.isPending ? "Saving" : "Save"}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
