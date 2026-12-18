import { useBundleId } from "@/features/bundle/params";
import { relativeTime } from "@/features/bundle/time";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { clsx } from "clsx";
import { ArrowLeft, Download, Loader2, RotateCw, Send, Sparkles, Tags } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { Button } from "@/components/ui/button";
import { Menu, MenuItem } from "@/components/ui/menu";
import { Empty, ErrorState, Loading } from "@/components/ui/states";
import { useMe } from "@/features/account/me";
import { useReviewerMode } from "@/features/review/mode";
import {
  type Breakdown,
  type BreakdownOp,
  type BreakdownProposal,
  editBreakdown,
  proposeBreakdown,
  readBreakdownTracker,
  suggestBreakdownLabels,
  type Target,
  updateBreakdown,
} from "@/lib/api";
import {
  getBreakdownOptions,
  getBreakdownProposalOptions,
  getBreakdownProposalQueryKey,
  getBreakdownQueryKey,
  getSpecDocOptions,
  getSpecDocQueryKey,
  listBreakdownProjectsOptions,
  listBreakdownTargetsOptions,
  listHandoffsQueryKey,
} from "@/lib/api/@tanstack/react-query.gen";
import { problemMessage } from "@/lib/problem";
import { ChangeSummaryDialog } from "./change-summary";
import { Coverage, Findings } from "./findings";
import { ItemDetail } from "./item-detail";
import { ItemRow } from "./row";

const select = "h-7 rounded-md border border-line-strong bg-surface px-1.5 text-xs text-ink";

// targetKey names a target in a select: the Linear site's ID, or github.
const targetKey = (t: { tracker: string; site_id?: string }) =>
  t.tracker === "linear" ? `linear:${t.site_id}` : "github";

// BreakdownPage is the one screen of a breakdown (docs/specs/breakdown-overhaul.md): one summary
// line, the work items as a list grouped by epic with when each can start, and the selected
// item in a detail pane edited in place. The push opens a change summary first. A person who
// cannot edit the doc reads it and comments on an item.
export function BreakdownPage({ docId, focusItem }: { docId: string; focusItem?: string }) {
  const bundleId = useBundleId();
  const qc = useQueryClient();
  const me = useMe();
  const mode = useReviewerMode();
  const canEdit = !mode.reviewer && !me.data?.guest;
  const doc = useQuery(getSpecDocOptions({ path: { docId } }));
  const bd = useQuery({ ...getBreakdownOptions({ path: { docId } }), retry: false });
  const targets = useQuery({ ...listBreakdownTargetsOptions({ path: { docId } }), enabled: canEdit });
  const [error, setError] = useState<string>();
  const [selected, setSelected] = useState<string | undefined>(focusItem);
  const [summary, setSummary] = useState(false);

  const key = getBreakdownQueryKey({ path: { docId } });
  const put = (b: Breakdown) => {
    qc.setQueryData(key, b);
    setError(undefined);
  };
  const fail = (err: unknown) => setError(problemMessage(err));

  // A job makes a proposal or a label suggestion, so no proxy cuts its model call. The page
  // polls it until it ends (docs/specs/breakdown-proposal-job.md).
  const proposal = useQuery({
    ...getBreakdownProposalOptions({ path: { docId } }),
    retry: false,
    refetchInterval: (q) => (proposing(q.state.data) ? 3000 : false),
  });
  const running = proposing(proposal.data);
  const ended = proposal.data?.status;
  useEffect(() => {
    if (ended === "complete") void qc.invalidateQueries({ queryKey: key });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ended, docId]);

  const edit = useMutation({
    mutationFn: async (ops: BreakdownOp[]) =>
      (await editBreakdown({ path: { docId }, body: { based_on: bd.data!.revision, ops }, throwOnError: true })).data,
    onSuccess: put,
    onError: (err) => {
      fail(err);
      void qc.invalidateQueries({ queryKey: key });
    },
  });
  const labels = useMutation({
    mutationFn: async () => (await suggestBreakdownLabels({ path: { docId }, throwOnError: true })).data,
    onSuccess: (p) => qc.setQueryData(getBreakdownProposalQueryKey({ path: { docId } }), p),
    onError: fail,
  });

  // The tracker owns the pushed issues: their state and the relations between them come back
  // from it each time the page opens.
  const pushed = !!bd.data?.items.some((it) => it.issue);
  const read = useMutation({
    mutationFn: async () => (await readBreakdownTracker({ path: { docId }, throwOnError: true })).data,
    onSuccess: put,
    onError: fail,
  });
  useEffect(() => {
    if (pushed && canEdit !== undefined) read.mutate();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [docId, pushed]);

  const b = bd.data;
  const live = useMemo(() => (b ? b.items.filter((it) => !it.removed && !it.canceled) : []), [b]);
  useEffect(() => {
    // On a wide screen the detail pane shows the first item. On a narrow one it covers the list,
    // so it opens only when the person picks an item.
    if (b && !selected && live[0] && window.matchMedia("(min-width: 1024px)").matches) setSelected(live[0].id);
  }, [b, selected, live]);
  useEffect(() => {
    if (focusItem) document.getElementById(`item-${focusItem}`)?.scrollIntoView({ block: "center" });
  }, [focusItem, b?.id]);

  if (doc.isPending || mode.pending || bd.isPending) return <Loading label="Loading the breakdown" />;
  if (doc.isError)
    return (
      <div className="mx-auto max-w-[860px] p-6">
        <ErrorState message={problemMessage(doc.error)} />
      </div>
    );
  const notReady = doc.data.verdict?.result !== "build_ready";
  const missing = bd.isError && (bd.error as { code?: string } | null)?.code === "no_breakdown";
  const item = b?.items.find((it) => it.id === selected);
  const tracker = b?.target?.tracker;
  const pushLabel = !b?.target
    ? "Push"
    : pushed
      ? `Sync with ${tracker === "linear" ? "Linear" : "GitHub"}`
      : tracker === "linear"
        ? "Create in Linear"
        : "Create GitHub issues";

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex min-h-12 shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-surface px-3 py-2 sm:px-4">
        <Link
          to="/bundles/$bundleId/docs/$docId"
          params={{ bundleId, docId }}
          className="inline-flex items-center gap-1 text-xs text-ink-2 hover:text-ink"
        >
          <ArrowLeft aria-hidden className="size-3.5" /> {doc.data.title}
        </Link>
        <h1 className="text-lg font-semibold tracking-tight">Breakdown</h1>
        {b ? <SummaryLine b={b} /> : null}
        {b && canEdit ? (
          <div className="ml-auto flex flex-wrap items-center gap-2">
            <TargetPicker
              b={b}
              docId={docId}
              targets={targets.data?.items ?? []}
              disabled={pushed || edit.isPending}
              onEdit={(ops) => edit.mutate(ops)}
            />
            <Menu
              trigger={
                <Button size="sm" variant="ghost" aria-label="More">
                  More
                </Button>
              }
            >
              {b.target && !running ? (
                <MenuItem icon={<Tags className="size-3.5" />} onSelect={() => labels.mutate()}>
                  Suggest labels again
                </MenuItem>
              ) : null}
              {pushed ? (
                <MenuItem icon={<RotateCw className="size-3.5" />} onSelect={() => read.mutate()}>
                  Read the tracker again
                </MenuItem>
              ) : null}
              {(["markdown", "csv", "jira"] as const).map((f) => (
                <MenuItem
                  key={f}
                  icon={<Download className="size-3.5" />}
                  onSelect={() => window.location.assign(`/api/v1/docs/${docId}/breakdown/export?format=${f}`)}
                >
                  {f === "jira" ? "Export for Jira (CSV)" : f === "csv" ? "Export as CSV" : "Export as markdown"}
                </MenuItem>
              ))}
            </Menu>
            <Button
              variant="primary"
              size="sm"
              icon={<Send className="size-3.5" />}
              disabled={!b.target || b.stale || edit.isPending}
              title={
                !b.target
                  ? "Choose where the breakdown goes first."
                  : b.stale
                    ? "Update the breakdown to the doc's version first."
                    : undefined
              }
              onClick={() => setSummary(true)}
            >
              {pushLabel}
            </Button>
          </div>
        ) : null}
      </div>

      {error ? (
        <div className="border-b border-line px-4 py-2">
          <ErrorState message={error} />
        </div>
      ) : null}
      {b && running ? (
        <p
          role="status"
          className="flex items-center gap-2 border-b border-line bg-sunken px-4 py-2 text-xs text-ink-2"
        >
          <Loader2 className="size-3.5 animate-spin" />
          {proposal.data?.kind === "labels" ? "Suggesting labels" : "Proposing"} since{" "}
          {relativeTime(proposal.data!.created_at)}.
        </p>
      ) : null}
      {b && proposal.data?.status === "failed" && proposal.data.kind === "labels" ? (
        <div className="border-b border-line px-4 py-2">
          <ErrorState message={proposal.data.error ?? "The label suggestion failed."} />
        </div>
      ) : null}
      {b?.stale ? (
        <StaleBanner b={b} docId={docId} canEdit={canEdit} notReady={notReady} onDone={put} onError={fail} />
      ) : null}

      {!b ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="mx-auto max-w-[640px] px-4 py-8">
            {missing ? (
              <Propose
                docId={docId}
                canEdit={canEdit}
                notReady={notReady}
                targets={targets.data?.items ?? []}
                proposal={proposal.data}
                running={running}
                onError={fail}
              />
            ) : (
              <ErrorState message={problemMessage(bd.error)} />
            )}
          </div>
        </div>
      ) : (
        <div className="grid min-h-0 flex-1 lg:grid-cols-[minmax(0,1fr)_minmax(380px,40%)]">
          <div className="min-h-0 overflow-y-auto border-line lg:border-r">
            <Findings b={b} canEdit={canEdit} onEdit={(ops) => edit.mutate(ops)} onSelect={setSelected} />
            {b.epics.map((e) => {
              const items = b.items.filter((it) => it.epic === e.id);
              if (!items.length) return null;
              return (
                <section key={e.id} aria-label={e.title}>
                  <h2 className="sticky top-0 z-10 flex items-baseline gap-2 border-b border-line bg-surface/95 px-4 py-1.5 backdrop-blur">
                    <span className="text-2xs font-semibold tracking-[var(--tracking-caps)] text-ink-3 uppercase">
                      {e.title}
                    </span>
                    {e.issue ? (
                      <span className="font-mono text-2xs text-ink-3">
                        {tracker === "linear" ? "milestone" : e.issue.key}
                      </span>
                    ) : null}
                  </h2>
                  <ul className="divide-y divide-line">
                    {items.map((it) => (
                      <ItemRow
                        key={it.id}
                        b={b}
                        item={it}
                        selected={it.id === selected}
                        onSelect={() => setSelected(it.id)}
                      />
                    ))}
                  </ul>
                </section>
              );
            })}
            <Coverage b={b} onSelect={setSelected} />
          </div>
          <aside
            aria-label="Work item"
            className={clsx(
              "min-h-0 overflow-y-auto bg-surface",
              item ? "fixed inset-0 z-30 lg:static lg:z-auto" : "hidden lg:block",
            )}
          >
            {item ? (
              <ItemDetail
                key={item.id}
                b={b}
                item={item}
                docId={docId}
                canEdit={canEdit}
                member={!me.data?.guest}
                busy={edit.isPending}
                onEdit={(ops) => edit.mutate(ops)}
                onChecked={put}
                onError={fail}
                onSelect={setSelected}
                onClose={() => setSelected(undefined)}
              />
            ) : (
              <p className="px-5 py-6 text-sm text-ink-3">Pick a work item to see and edit it.</p>
            )}
          </aside>
        </div>
      )}
      {summary && b ? (
        <ChangeSummaryDialog
          b={b}
          docId={docId}
          notReady={notReady}
          onClose={() => setSummary(false)}
          onPushed={(r) => {
            put(r.breakdown);
            void qc.invalidateQueries({ queryKey: listHandoffsQueryKey({ path: { docId } }) });
            void qc.invalidateQueries({ queryKey: getSpecDocQueryKey({ path: { docId } }) });
          }}
        />
      ) : null}
    </div>
  );
}

// SummaryLine is the one line that says what the breakdown holds: its size against the range,
// how many items can start now, and what blocks the push.
function SummaryLine({ b }: { b: Breakdown }) {
  const live = b.items.filter((it) => !it.removed && !it.canceled);
  const now = live.filter(
    (it) => it.start.now && !it.tracker_state?.state_type.match(/started|completed|canceled/),
  ).length;
  const groups = new Set(live.map((it) => it.epic)).size;
  const parts = [
    `${live.length} item${live.length === 1 ? "" : "s"}`,
    groups > 1 ? `${groups} ${b.target?.tracker === "github" ? "epics" : "milestones"}` : "",
    `${now} can start now`,
    b.must ? `${b.must} must fix` : "",
  ].filter(Boolean);
  const outside = live.length < b.item_range.min || live.length > b.item_range.max;
  return (
    <span className="text-xs text-ink-2">
      {parts.join(" · ")}
      <span className={clsx("ml-2", outside ? "text-warn" : "text-ink-3")}>
        {b.size} doc: {b.item_range.min}–{b.item_range.max} items
      </span>
    </span>
  );
}

// TargetPicker sets where the breakdown goes: a Linear site with a new or an existing project,
// or GitHub Issues. A pushed breakdown stays where it went.
function TargetPicker({
  b,
  docId,
  targets,
  disabled,
  onEdit,
}: {
  b: Breakdown;
  docId: string;
  targets: Target[];
  disabled: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
}) {
  const t = b.target;
  const linear = t?.tracker === "linear";
  const projects = useQuery({ ...listBreakdownProjectsOptions({ path: { docId } }), enabled: linear && !disabled });
  const ready = targets.filter((x) => x.ready);
  const set = (key: string, project = "") => {
    const x = ready.find((r) => targetKey(r) === key);
    if (!x) return;
    onEdit([{ op: "set_target", tracker: x.tracker, site: x.site_id, project }]);
  };
  if (ready.length === 0 && !t) {
    return <span className="text-xs text-ink-3">No tracker: an admin adds a Linear site or connects GitHub.</span>;
  }
  return (
    <div className="flex items-center gap-1.5 text-xs text-ink-2">
      Goes to
      {ready.length > 1 && !disabled ? (
        <select
          aria-label="Where the breakdown goes"
          className={select}
          value={t ? targetKey(t) : ""}
          onChange={(e) => set(e.target.value)}
        >
          {!t ? <option value="">Choose…</option> : null}
          {ready.map((x) => (
            <option key={targetKey(x)} value={targetKey(x)}>
              {x.tracker === "linear" ? `Linear · ${x.name}` : x.name}
            </option>
          ))}
        </select>
      ) : (
        <span className="font-medium text-ink">{t ? (linear ? `Linear · ${t.name}` : t.name) : ready[0]?.name}</span>
      )}
      {linear ? (
        disabled ? (
          t?.project_url ? (
            <a href={t.project_url} target="_blank" rel="noreferrer" className="font-medium text-ink hover:underline">
              {t.project_name}
            </a>
          ) : null
        ) : (
          <select
            aria-label="Linear project"
            className={select}
            value={t?.project_id ?? ""}
            onChange={(e) => set(targetKey(t!), e.target.value)}
          >
            <option value="">New project</option>
            {(projects.data?.items ?? []).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        )
      ) : null}
    </div>
  );
}

// StaleBanner says the doc moved on, and updates the breakdown to its version. A doc that is not
// Build Ready needs the person's word, as a proposal does.
function StaleBanner({
  b,
  docId,
  canEdit,
  notReady,
  onDone,
  onError,
}: {
  b: Breakdown;
  docId: string;
  canEdit: boolean;
  notReady: boolean;
  onDone: (b: Breakdown) => void;
  onError: (err: unknown) => void;
}) {
  const [anyway, setAnyway] = useState(false);
  const update = useMutation({
    mutationFn: async () =>
      (
        await updateBreakdown({
          path: { docId },
          body: { based_on: b.revision, acknowledged: anyway || undefined },
          throwOnError: true,
        })
      ).data,
    onSuccess: onDone,
    onError,
  });
  const changed = b.items.filter((it) => it.changed.length > 0).length;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-warn/40 bg-warn-soft px-4 py-2 text-sm">
      <p className="min-w-0 flex-1 text-ink">
        The doc is at version {b.current_version_number}. This breakdown quotes version {b.version_number}. {changed}{" "}
        item
        {changed === 1 ? "" : "s"} changed
        {b.new_trace_ids.length
          ? `, and ${b.new_trace_ids.join(", ")} ${b.new_trace_ids.length === 1 ? "is" : "are"} new`
          : ""}
        . The next push rewrites unstarted issues and comments on started ones.
      </p>
      {canEdit ? (
        <>
          {notReady ? (
            <label className="flex items-center gap-1.5 text-xs">
              <input
                type="checkbox"
                className="accent-[var(--color-accent)]"
                checked={anyway}
                onChange={(e) => setAnyway(e.target.checked)}
              />
              Not Build Ready: update anyway
            </label>
          ) : null}
          <Button
            size="sm"
            icon={<RotateCw className="size-3.5" />}
            disabled={update.isPending || (notReady && !anyway)}
            onClick={() => update.mutate()}
          >
            Update to version {b.current_version_number}
          </Button>
        </>
      ) : null}
    </div>
  );
}

// Propose starts the first breakdown, with where it goes: the proposal suggests that tracker's
// labels.
function Propose({
  docId,
  canEdit,
  notReady,
  targets,
  proposal,
  running,
  onError,
}: {
  docId: string;
  canEdit: boolean;
  notReady: boolean;
  targets: Target[];
  proposal?: BreakdownProposal;
  running: boolean;
  onError: (err: unknown) => void;
}) {
  const qc = useQueryClient();
  const ready = targets.filter((t) => t.ready);
  const [choice, setChoice] = useState("");
  const [anyway, setAnyway] = useState(false);
  const chosen = ready.find((t) => targetKey(t) === choice) ?? ready[0];
  const propose = useMutation({
    mutationFn: async () =>
      (
        await proposeBreakdown({
          path: { docId },
          body: {
            acknowledged: anyway || undefined,
            ...(chosen ? { tracker: chosen.tracker, site_id: chosen.site_id } : {}),
          },
          throwOnError: true,
        })
      ).data,
    onSuccess: (p) => qc.setQueryData(getBreakdownProposalQueryKey({ path: { docId } }), p),
    onError,
  });
  const busy = propose.isPending || running;
  return (
    <Empty title="No breakdown yet">
      <p>
        Speccy splits the doc into work items. One item is one agent session: a slice one coding agent builds and one
        person reviews as one pull request. Each item quotes its criteria from the doc, and you edit it before anything
        reaches a tracker.
      </p>
      {proposal?.status === "failed" ? (
        <div className="mt-3 text-left">
          <ErrorState message={proposal.error ?? "The breakdown proposal failed. Propose again."} />
        </div>
      ) : null}
      {canEdit ? (
        <div className="mt-4 flex flex-col items-center gap-3">
          {ready.length > 1 ? (
            <label className="flex items-center gap-2 text-sm">
              Goes to
              <select
                aria-label="Where the breakdown goes"
                className={select}
                value={chosen ? targetKey(chosen) : ""}
                onChange={(e) => setChoice(e.target.value)}
              >
                {ready.map((t) => (
                  <option key={targetKey(t)} value={targetKey(t)}>
                    {t.tracker === "linear" ? `Linear · ${t.name}` : t.name}
                  </option>
                ))}
              </select>
            </label>
          ) : chosen ? (
            <p className="text-xs text-ink-3">
              It goes to {chosen.tracker === "linear" ? `Linear · ${chosen.name}` : chosen.name}.
            </p>
          ) : (
            <p className="text-xs text-ink-3">
              No tracker yet: an admin adds a Linear site or connects GitHub in Admin. You can still propose and export.
            </p>
          )}
          {notReady ? (
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                className="accent-[var(--color-accent)]"
                checked={anyway}
                onChange={(e) => setAnyway(e.target.checked)}
              />
              The doc is not Build Ready. Propose it anyway.
            </label>
          ) : null}
          <Button
            variant="primary"
            icon={busy ? <Loader2 className="size-4 animate-spin" /> : <Sparkles className="size-4" />}
            disabled={busy || (notReady && !anyway)}
            onClick={() => propose.mutate()}
          >
            {busy ? "Proposing the breakdown" : "Propose a breakdown"}
          </Button>
          {running && proposal ? (
            <p role="status" className="text-xs text-ink-3">
              Started {relativeTime(proposal.created_at)}. A long doc takes a few minutes. You can leave this page.
            </p>
          ) : null}
        </div>
      ) : null}
    </Empty>
  );
}

function proposing(p: BreakdownProposal | undefined): boolean {
  return p?.status === "queued" || p?.status === "running";
}
