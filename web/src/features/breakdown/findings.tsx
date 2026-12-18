import { clsx } from "clsx";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { Breakdown, BreakdownFinding, BreakdownOp } from "@/lib/api";
import { checkDocsURL } from "@/lib/docs";

export const coverLabel: Record<string, string> = {
  out_of_scope: "Out of scope",
  covered_elsewhere: "Covered elsewhere",
  no_build: "No build work",
};

const small = "h-7 rounded-md border border-line-strong bg-surface px-1.5 text-xs text-ink";

// Findings lists the breakdown's failed checks, MUST first. A coverage finding carries its fix:
// add the trace ID to an item, or say why it needs none.
export function Findings({
  b,
  canEdit,
  onEdit,
  onSelect,
}: {
  b: Breakdown;
  canEdit: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
  onSelect: (item: string) => void;
}) {
  const sorted = [...b.findings].sort((x, y) => (x.level === y.level ? 0 : x.level === "MUST" ? -1 : 1));
  if (sorted.length === 0) return null;
  return (
    <section aria-label="Findings" className="border-b border-line">
      <ul className="divide-y divide-line">
        {sorted.map((f, i) => (
          <FindingRow
            key={`${f.slug}-${f.trace_id ?? f.items.join(",")}-${i}`}
            b={b}
            f={f}
            canEdit={canEdit}
            onEdit={onEdit}
            onSelect={onSelect}
          />
        ))}
      </ul>
    </section>
  );
}

function FindingRow({
  b,
  f,
  canEdit,
  onEdit,
  onSelect,
}: {
  b: Breakdown;
  f: BreakdownFinding;
  canEdit: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
  onSelect: (item: string) => void;
}) {
  const [answer, setAnswer] = useState("");
  const [reason, setReason] = useState("");
  const [into, setInto] = useState("");
  const coverage = f.slug === "breakdown.coverage" && !!f.trace_id;
  return (
    <li className={clsx("px-4 py-2.5 text-sm", f.level === "MUST" ? "bg-bad-soft" : "bg-surface")}>
      <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
        <span className={clsx("text-2xs font-semibold", f.level === "MUST" ? "text-bad" : "text-warn")}>{f.level}</span>
        <p className="min-w-0 flex-1 text-ink">{f.message}</p>
        {f.items.slice(0, 3).map((id) => (
          <button
            key={id}
            type="button"
            className="font-mono text-2xs text-ink-2 underline-offset-2 hover:underline"
            onClick={() => onSelect(id)}
          >
            {id}
          </button>
        ))}
        <a
          href={checkDocsURL(f.slug)}
          target="_blank"
          rel="noreferrer"
          className="font-mono text-2xs text-ink-3 hover:text-ink"
        >
          {f.slug}
        </a>
      </div>
      {coverage && canEdit ? (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <select
            aria-label={`The item for ${f.trace_id}`}
            value={into}
            onChange={(e) => setInto(e.target.value)}
            className={small}
          >
            <option value="">Add to an item…</option>
            {b.items
              .filter((it) => !it.issue)
              .map((it) => (
                <option key={it.id} value={it.id}>
                  {it.title}
                </option>
              ))}
          </select>
          <Button
            size="sm"
            disabled={!into}
            onClick={() => onEdit([{ op: "move_trace", trace_id: f.trace_id, from: "", to: into }])}
          >
            Add
          </Button>
          <span className="text-xs text-ink-3">or</span>
          <select
            aria-label={`Why ${f.trace_id} needs no item`}
            value={answer}
            onChange={(e) => setAnswer(e.target.value)}
            className={small}
          >
            <option value="">It needs no item…</option>
            {b.cover_answers.map((a) => (
              <option key={a} value={a}>
                {coverLabel[a] ?? a}
              </option>
            ))}
          </select>
          {answer ? (
            <>
              <Input
                aria-label="Reason"
                className="h-7 max-w-64 text-xs"
                placeholder="Why"
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
              <Button
                size="sm"
                disabled={!reason.trim()}
                onClick={() =>
                  onEdit([
                    {
                      op: "cover",
                      trace_id: f.trace_id,
                      answer: answer as BreakdownOp["answer"],
                      reason: reason.trim(),
                    },
                  ])
                }
              >
                Save
              </Button>
            </>
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

// Coverage shows each trace ID of the doc with the items that hold it.
export function Coverage({ b, onSelect }: { b: Breakdown; onSelect: (item: string) => void }) {
  const covered = b.coverage.filter((c) => c.items.length > 0 || c.cover).length;
  return (
    <details className="border-t border-line px-4 py-3 text-sm">
      <summary className="cursor-pointer text-xs text-ink-2">
        {covered} of {b.coverage.length} trace IDs covered
      </summary>
      <ul className="mt-2 space-y-1">
        {b.coverage.map((c) => (
          <li key={c.trace_id} className="flex gap-2 text-xs">
            <span className="w-20 shrink-0 font-mono text-ink-2">{c.trace_id}</span>
            <span className="min-w-0 flex-1 truncate text-ink-3" title={c.text}>
              {c.text}
            </span>
            {c.items.length ? (
              c.items.map((id) => (
                <button
                  key={id}
                  type="button"
                  className="font-mono text-ink-2 hover:underline"
                  onClick={() => onSelect(id)}
                >
                  {id}
                </button>
              ))
            ) : c.cover ? (
              <span className="text-ink-3">{coverLabel[c.cover] ?? c.cover}</span>
            ) : (
              <span className="text-bad">none</span>
            )}
          </li>
        ))}
      </ul>
    </details>
  );
}
