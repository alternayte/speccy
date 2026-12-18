import { clsx } from "clsx";
import type { Breakdown, WorkItem } from "@/lib/api";

// startText says when an item can start: now, or after the items it waits for.
export function startText(it: WorkItem): string {
  if (it.removed || it.canceled) return "";
  if (it.tracker_state && ["started", "completed", "canceled"].includes(it.tracker_state.state_type)) return "";
  if (it.start.now) return "Starts now";
  const ids = it.start.after;
  return `After ${ids.slice(0, 2).join(", ")}${ids.length > 2 ? ` +${ids.length - 2}` : ""}`;
}

type Tone = "bad" | "warn" | "ok" | "accent" | "muted";

const tones: Record<Tone, string> = {
  bad: "bg-bad-soft text-bad",
  warn: "bg-warn-soft text-warn",
  ok: "bg-ok-soft text-ok",
  accent: "bg-accent-soft text-accent",
  muted: "bg-sunken text-ink-2",
};

// chip is the one state of an item: a MUST finding, its place in the tracker, or a draft.
function chip(b: Breakdown, it: WorkItem): { text: string; tone: Tone } {
  if (it.canceled) return { text: "Canceled", tone: "muted" };
  if (it.removed) return { text: "Left the doc", tone: "warn" };
  if (b.findings.some((f) => f.level === "MUST" && f.items.includes(it.id))) return { text: "Must fix", tone: "bad" };
  const st = it.tracker_state;
  if (st) {
    switch (st.state_type) {
      case "completed":
        return { text: st.state, tone: "ok" };
      case "started":
        return { text: st.state, tone: "accent" };
      case "canceled":
        return { text: st.state, tone: "muted" };
    }
    return { text: st.delegate ? `Delegated · ${st.state}` : st.state, tone: "muted" };
  }
  if (it.issue) return { text: "Pushed", tone: "muted" };
  if (it.changed.length) return { text: "Changed", tone: "warn" };
  return { text: "Draft", tone: "muted" };
}

export function StateChip({ b, item }: { b: Breakdown; item: WorkItem }) {
  const c = chip(b, item);
  return (
    <span className={clsx("shrink-0 rounded-full px-2 py-0.5 text-2xs font-medium whitespace-nowrap", tones[c.tone])}>
      {c.text}
    </span>
  );
}

// ItemRow is one work item in the list: the title first, then one muted line, and one state
// chip at a fixed place.
export function ItemRow({
  b,
  item: it,
  selected,
  onSelect,
}: {
  b: Breakdown;
  item: WorkItem;
  selected: boolean;
  onSelect: () => void;
}) {
  const where = it.team?.key ?? (b.target?.tracker === "github" ? it.repos[0] : "") ?? "";
  const meta = [it.issue?.key ?? it.id, where, startText(it)].filter(Boolean).join(" · ");
  return (
    <li>
      <button
        type="button"
        id={`item-${it.id}`}
        aria-current={selected ? "true" : undefined}
        onClick={onSelect}
        className={clsx(
          "flex w-full items-center gap-3 border-l-2 px-4 py-2 text-left",
          selected ? "border-accent bg-sunken" : "border-transparent hover:bg-sunken/60",
          (it.removed || it.canceled) && "opacity-60",
        )}
      >
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium text-ink">{it.title}</span>
          <span className="block truncate text-xs text-ink-3">{meta}</span>
        </span>
        <StateChip b={b} item={it} />
      </button>
    </li>
  );
}
