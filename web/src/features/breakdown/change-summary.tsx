import { useMutation, useQuery } from "@tanstack/react-query";
import { Loader2, Send } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { ErrorState, Loading } from "@/components/ui/states";
import { type Breakdown, type ChangeSummary, pushBreakdown, type PushResult, type SummaryIssue } from "@/lib/api";
import { getBreakdownPlanOptions } from "@/lib/api/@tanstack/react-query.gen";
import { problemMessage } from "@/lib/problem";

// ChangeSummaryDialog shows what a push creates and changes in the tracker, before it writes
// anything, and pushes on the person's word (docs/specs/breakdown-overhaul.md).
export function ChangeSummaryDialog({
  b,
  docId,
  notReady,
  onClose,
  onPushed,
}: {
  b: Breakdown;
  docId: string;
  notReady: boolean;
  onClose: () => void;
  onPushed: (r: PushResult) => void;
}) {
  const plan = useQuery({ ...getBreakdownPlanOptions({ path: { docId } }), staleTime: 0, gcTime: 0 });
  const [cancel, setCancel] = useState<string[]>([]);
  const [anyway, setAnyway] = useState(false);
  const push = useMutation({
    mutationFn: async () =>
      (
        await pushBreakdown({
          path: { docId },
          body: { based_on: b.revision, cancel, acknowledged: anyway || undefined },
          throwOnError: true,
        })
      ).data,
    onSuccess: onPushed,
  });
  const s = plan.data;
  const title = (id: string) => b.items.find((it) => it.id === id)?.title ?? id;
  const blocked = !!s && s.blocking.length > 0;
  const empty = !!s && s.nothing && cancel.length === 0;
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && !push.isPending && onClose()}
      title={s ? `Push to ${s.where}` : "Push"}
      description="What the push creates and changes now. Nothing is written until you push."
      footer={
        push.data ? (
          <Button variant="primary" onClick={onClose}>
            Close
          </Button>
        ) : (
          <>
            <Button variant="ghost" onClick={onClose} disabled={push.isPending}>
              Cancel
            </Button>
            <Button
              variant="primary"
              icon={push.isPending ? <Loader2 className="size-3.5 animate-spin" /> : <Send className="size-3.5" />}
              disabled={!s || blocked || empty || push.isPending || (notReady && !anyway)}
              onClick={() => push.mutate()}
            >
              {push.isPending ? "Pushing" : "Push"}
            </Button>
          </>
        )
      }
    >
      {plan.isPending ? <Loading label="Reading the tracker" /> : null}
      {plan.isError ? <ErrorState message={problemMessage(plan.error)} /> : null}
      {push.data ? (
        <p role="status" className="text-sm text-ink">
          {push.data.done.length ? `The push ${push.data.done.join(", ")}.` : "The tracker already held the breakdown."}
        </p>
      ) : s ? (
        <Summary s={s} title={title} cancel={cancel} onCancel={setCancel} />
      ) : null}
      {s && !push.data && notReady ? (
        <label className="mt-3 flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            className="accent-[var(--color-accent)]"
            checked={anyway}
            onChange={(e) => setAnyway(e.target.checked)}
          />
          The doc is not Build Ready. Push anyway; the handoff records the verdict.
        </label>
      ) : null}
      {push.error ? (
        <div className="mt-3">
          <ErrorState message={problemMessage(push.error)} />
        </div>
      ) : null}
    </Dialog>
  );
}

function Summary({
  s,
  title,
  cancel,
  onCancel,
}: {
  s: ChangeSummary;
  title: (id: string) => string;
  cancel: string[];
  onCancel: (ids: string[]) => void;
}) {
  return (
    <div className="space-y-4 text-sm">
      {s.blocking.length ? (
        <ul className="space-y-1 rounded-md border border-bad/30 bg-bad-soft px-3 py-2 text-ink">
          {s.blocking.map((x) => (
            <li key={x}>{x}</li>
          ))}
        </ul>
      ) : null}
      {s.project ? (
        <p>
          {s.project.new ? "New project " : "Project "}
          <span className="font-medium">{s.project.name}</span>
          {s.milestones.length
            ? `, with ${s.milestones.length} milestone${s.milestones.length === 1 ? "" : "s"}: ${s.milestones.map((m) => m.title).join(", ")}`
            : ""}
        </p>
      ) : s.parent_repo && s.milestones.length ? (
        <p>
          {s.milestones.length} parent issue{s.milestones.length === 1 ? "" : "s"} in{" "}
          <span className="font-mono">{s.parent_repo}</span>: {s.milestones.map((m) => m.title).join(", ")}
        </p>
      ) : null}
      {s.site_labels.length ? <p className="text-ink-2">New workspace labels: {s.site_labels.join(", ")}</p> : null}
      {s.issues.length ? (
        <Block title={`${s.issues.length} new issue${s.issues.length === 1 ? "" : "s"}`}>
          <ul className="divide-y divide-line">
            {s.issues.map((is) => (
              <li key={is.item} className="py-1.5">
                <div className="flex items-baseline gap-2">
                  <span className="w-8 shrink-0 font-mono text-2xs text-ink-3">{is.item}</span>
                  <span className="min-w-0 flex-1 truncate">{is.title}</span>
                  <span className="shrink-0 font-mono text-2xs text-ink-2">{is.team?.key ?? is.repo ?? ""}</span>
                </div>
                <div className="ml-10 text-xs text-ink-3">
                  {[
                    is.milestone,
                    is.labels.length ? is.labels.join(", ") : "",
                    is.delegate ? `delegate ${is.delegate}` : is.assignee ? `assignee ${is.assignee}` : "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </div>
                {is.notes.map((n) => (
                  <p key={n} className="ml-10 text-xs text-warn">
                    {n}
                  </p>
                ))}
              </li>
            ))}
          </ul>
        </Block>
      ) : null}
      {s.relations.length ? (
        <Block title={`${s.relations.length} blocking relation${s.relations.length === 1 ? "" : "s"}`}>
          <ul className="space-y-0.5 text-xs text-ink-2">
            {s.relations.map((r) => (
              <li key={`${r.blocker}-${r.blocked}`}>
                {title(r.blocker)} blocks {title(r.blocked)}
              </li>
            ))}
          </ul>
        </Block>
      ) : null}
      <Changes
        title="Rewritten from the new doc version"
        note="Not started, so Speccy replaces the text."
        items={s.rewrites}
      />
      <Changes
        title="Commented on"
        note="Started, so the text stays and a comment names the change."
        items={s.comments}
      />
      {s.cancels.length ? (
        <Block title="Left the doc">
          <ul className="space-y-1">
            {s.cancels.map((c) => (
              <li key={c.item}>
                <label className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    className="accent-[var(--color-accent)]"
                    checked={cancel.includes(c.item)}
                    onChange={(e) =>
                      onCancel(e.target.checked ? [...cancel, c.item] : cancel.filter((x) => x !== c.item))
                    }
                  />
                  Cancel <span className="font-mono text-xs">{c.key}</span> {c.title}
                </label>
              </li>
            ))}
          </ul>
        </Block>
      ) : null}
      {s.nothing && s.cancels.length === 0 && !s.blocking.length ? (
        <p className="text-ink-2">The tracker holds the whole breakdown. Nothing to push.</p>
      ) : null}
    </div>
  );
}

function Block({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h3 className="mb-1 text-2xs font-semibold tracking-[var(--tracking-caps)] text-ink-3 uppercase">{title}</h3>
      {children}
    </section>
  );
}

function Changes({ title, note, items }: { title: string; note: string; items: SummaryIssue[] }) {
  if (!items.length) return null;
  return (
    <Block title={title}>
      <p className="mb-1 text-xs text-ink-3">{note}</p>
      <ul className="space-y-1">
        {items.map((c) => (
          <li key={c.item}>
            <span className="font-mono text-xs">{c.key}</span> {c.title}
            <ul className="ml-4 list-disc text-xs text-ink-2">
              {c.changed.map((x) => (
                <li key={x}>{x}</li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
    </Block>
  );
}
