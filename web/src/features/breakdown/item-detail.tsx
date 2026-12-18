import { useMutation, useQuery } from "@tanstack/react-query";
import { clsx } from "clsx";
import { Bot, Check, Copy, ExternalLink, Loader2, MessageSquare, Sparkles, X } from "lucide-react";
import { useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input, Textarea } from "@/components/ui/input";
import { ErrorState } from "@/components/ui/states";
import { type Breakdown, type BreakdownOp, checkBreakdownReaders, type WorkItem } from "@/lib/api";
import {
  listBreakdownAssigneesOptions,
  listBreakdownLabelsOptions,
  openBundleThreadMutation,
} from "@/lib/api/@tanstack/react-query.gen";
import { problemMessage } from "@/lib/problem";
import { StateChip, startText } from "./row";

const small = "h-7 rounded-md border border-line-strong bg-surface px-1.5 text-xs text-ink";

// ItemDetail is the right pane of the breakdown screen: one work item, edited in place. A person
// who cannot edit reads it and comments.
export function ItemDetail({
  b,
  item: it,
  docId,
  canEdit,
  member,
  busy,
  onEdit,
  onChecked,
  onError,
  onSelect,
  onClose,
}: {
  b: Breakdown;
  item: WorkItem;
  docId: string;
  canEdit: boolean;
  member: boolean;
  busy: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
  onChecked: (b: Breakdown) => void;
  onError: (err: unknown) => void;
  onSelect: (id: string) => void;
  onClose: () => void;
}) {
  const pushed = !!it.issue;
  const edit = canEdit && !it.removed && !it.canceled;
  const findings = b.findings.filter((f) => f.items.includes(it.id));
  const others = b.items.filter((x) => x.id !== it.id && !x.removed && !x.canceled);
  const readers = useMutation({
    mutationFn: async () =>
      (await checkBreakdownReaders({ path: { docId }, body: { item: it.id }, throwOnError: true })).data,
    onSuccess: onChecked,
    onError,
  });
  return (
    <div className="space-y-5 px-4 py-4 sm:px-5">
      <header className="space-y-1.5">
        <div className="flex items-center gap-2">
          <span className="font-mono text-2xs text-ink-3">{it.id}</span>
          <StateChip b={b} item={it} />
          {it.issue ? (
            <a
              href={it.issue.url}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 font-mono text-xs text-ink-2 hover:text-ink"
            >
              {it.issue.key} <ExternalLink aria-hidden className="size-3" />
            </a>
          ) : null}
          <button
            type="button"
            aria-label="Close the item"
            className="ml-auto text-ink-3 hover:text-ink lg:hidden"
            onClick={onClose}
          >
            <X className="size-4" />
          </button>
        </div>
        <InlineText
          value={it.title}
          disabled={!edit}
          label="Title"
          className="text-md font-semibold text-ink"
          onSave={(title) => onEdit([{ op: "set_title", item: it.id, title }])}
        />
        <p className="text-xs text-ink-2">
          {[
            it.team ? `${it.team.key} · ${it.team.name}` : "",
            startText(it),
            it.tracker_state?.assignee ? `assignee ${it.tracker_state.assignee}` : "",
            it.tracker_state?.delegate ? `delegate ${it.tracker_state.delegate}` : "",
          ]
            .filter(Boolean)
            .join(" · ")}
        </p>
        {it.removed ? (
          <p className="text-xs text-warn">
            Every trace ID this item built left the doc. The next push offers to cancel its issue.
          </p>
        ) : null}
      </header>

      {findings.length ? (
        <ul className="space-y-1 text-xs">
          {findings.map((f, i) => (
            <li key={i} className={f.level === "MUST" ? "text-bad" : "text-warn"}>
              {f.message}
            </li>
          ))}
        </ul>
      ) : null}
      {it.changed.length ? (
        <ul className="space-y-0.5 text-xs text-warn">
          {it.changed.map((c) => (
            <li key={c}>{c}</li>
          ))}
        </ul>
      ) : null}

      <Field label="Criteria" hint="Each is a quote from the doc. To change one, change the doc.">
        <ul className="space-y-2">
          {it.criteria.map((c) => (
            <li key={c.quote} className="border-l-2 border-line pl-2.5 text-sm text-ink">
              {c.quote}
              <span className="block text-2xs text-ink-3">
                {c.doc ? `${c.doc} › ` : ""}
                {c.heading_path.join(" › ")}
              </span>
            </li>
          ))}
        </ul>
      </Field>

      <Field label="Trace IDs">
        <div className="flex flex-wrap items-center gap-1.5">
          {it.trace_ids.length === 0 && it.heading_path.length ? (
            <span className="text-xs text-ink-3">{it.heading_path.join(" › ")}</span>
          ) : null}
          {it.trace_ids.map((t) =>
            edit && !pushed ? (
              <TraceChip key={t} b={b} item={it} traceId={t} onEdit={onEdit} />
            ) : (
              <span key={t} className="rounded-full bg-sunken px-1.5 py-0.5 font-mono text-2xs text-ink-2">
                {t}
              </span>
            ),
          )}
        </div>
      </Field>

      <Labels b={b} item={it} docId={docId} edit={edit && !pushed} onEdit={onEdit} />

      <Field label="Repo" hint={b.target?.tracker === "linear" ? "The repo picks the Linear team." : undefined}>
        <InlineText
          value={it.repos.join(", ")}
          disabled={!edit || pushed}
          label="Repos"
          placeholder="owner/name"
          className="font-mono text-xs text-ink"
          onSave={(v) =>
            onEdit([
              {
                op: "set_repos",
                item: it.id,
                repos: v
                  .split(",")
                  .map((r) => r.trim())
                  .filter(Boolean),
              },
            ])
          }
        />
      </Field>

      <Field label="Depends on" hint={pushed ? "Linear owns this now. A change here writes there at once." : undefined}>
        {others.length === 0 ? (
          <p className="text-xs text-ink-3">No other item.</p>
        ) : (
          <ul className="space-y-1">
            {others.map((x) => (
              <li key={x.id}>
                <label className="flex items-center gap-2 text-sm">
                  <input
                    type="checkbox"
                    className="accent-[var(--color-accent)]"
                    disabled={!edit || busy}
                    checked={it.depends_on.includes(x.id)}
                    onChange={(e) =>
                      onEdit([
                        {
                          op: "set_dependencies",
                          item: it.id,
                          depends_on: e.target.checked
                            ? [...it.depends_on, x.id]
                            : it.depends_on.filter((d) => d !== x.id),
                        },
                      ])
                    }
                  />
                  <span className="font-mono text-2xs text-ink-3">{x.id}</span>
                  <button
                    type="button"
                    className="min-w-0 truncate text-left hover:underline"
                    onClick={() => onSelect(x.id)}
                  >
                    {x.title}
                  </button>
                </label>
              </li>
            ))}
          </ul>
        )}
      </Field>

      <AssigneeField b={b} item={it} docId={docId} edit={edit && !pushed} onEdit={onEdit} />

      {it.answers.length ? (
        <Field label={`${it.answers.length} build answer${it.answers.length === 1 ? "" : "s"}`}>
          <ul className="space-y-1 text-xs">
            {it.answers.map((a) => (
              <li key={a.question}>
                <span className="font-medium text-ink">{a.question}</span>{" "}
                <span className="text-ink-2">{a.answer}</span>
              </li>
            ))}
          </ul>
        </Field>
      ) : null}
      {it.questions.length ? (
        <Field label="Open questions">
          <ul className="list-disc space-y-0.5 pl-5 text-xs text-ink-2">
            {it.questions.map((q) => (
              <li key={q}>{q}</li>
            ))}
          </ul>
        </Field>
      ) : null}

      <Field label="Note">
        <InlineText
          value={it.note ?? ""}
          disabled={!edit}
          multiline
          label="Note"
          placeholder={edit ? "Add a note for the builder" : "No note"}
          className="text-sm whitespace-pre-wrap text-ink-2"
          onSave={(note) => onEdit([{ op: "set_note", item: it.id, note }])}
        />
      </Field>

      {edit && !pushed ? <Restructure b={b} item={it} busy={busy} onEdit={onEdit} /> : null}

      <div className="flex flex-wrap items-center gap-2 border-t border-line pt-4">
        <CopyPrompt prompt={it.prompt} />
        {canEdit ? (
          <Button
            size="sm"
            icon={readers.isPending ? <Loader2 className="size-3.5 animate-spin" /> : <Sparkles className="size-3.5" />}
            disabled={readers.isPending}
            onClick={() => readers.mutate()}
          >
            {readers.isPending ? "Readers are reading" : "Check with readers"}
          </Button>
        ) : null}
        {it.readers ? (
          <span
            className={clsx(
              "text-xs",
              !it.readers.current ? "text-ink-3" : it.readers.diverge ? "text-warn" : "text-ok",
            )}
          >
            {!it.readers.current
              ? "The item changed after the readers read it."
              : it.readers.diverge
                ? `Two readers would build different things. ${it.readers.reason}`
                : "Two readers would build the same thing."}
          </span>
        ) : null}
      </div>
      {!canEdit && member ? <Comment docId={docId} item={it} /> : null}
    </div>
  );
}

function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <section>
      <h3 className="mb-1.5 text-2xs font-semibold tracking-[var(--tracking-caps)] text-ink-3 uppercase">{label}</h3>
      {children}
      {hint ? <p className="mt-1 text-2xs text-ink-3">{hint}</p> : null}
    </section>
  );
}

// InlineText is text a click makes editable. Enter or leaving the field saves; Escape cancels.
function InlineText({
  value,
  disabled,
  label,
  placeholder,
  multiline,
  className,
  onSave,
}: {
  value: string;
  disabled: boolean;
  label: string;
  placeholder?: string;
  multiline?: boolean;
  className?: string;
  onSave: (v: string) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(value);
  useEffect(() => setDraft(value), [value]);
  const save = () => {
    setEditing(false);
    if (draft.trim() !== value.trim()) onSave(draft.trim());
  };
  if (!editing) {
    return (
      <button
        type="button"
        disabled={disabled}
        aria-label={disabled ? undefined : `Edit ${label.toLowerCase()}`}
        className={clsx(
          "block w-full rounded text-left",
          !disabled && "hover:bg-sunken",
          className,
          !value && "text-ink-3",
        )}
        onClick={() => setEditing(true)}
      >
        {value || placeholder || "—"}
      </button>
    );
  }
  const common = {
    "aria-label": label,
    autoFocus: true,
    value: draft,
    onBlur: save,
    onKeyDown: (e: React.KeyboardEvent) => {
      if (e.key === "Escape") {
        setDraft(value);
        setEditing(false);
      }
      if (e.key === "Enter" && (!multiline || e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        save();
      }
    },
  };
  return multiline ? (
    <Textarea {...common} rows={3} className="font-sans text-sm" onChange={(e) => setDraft(e.target.value)} />
  ) : (
    <Input {...common} onChange={(e) => setDraft(e.target.value)} />
  );
}

// TraceChip moves one trace ID to another item, or out of every item.
function TraceChip({
  b,
  item,
  traceId,
  onEdit,
}: {
  b: Breakdown;
  item: WorkItem;
  traceId: string;
  onEdit: (ops: BreakdownOp[]) => void;
}) {
  return (
    <span className="inline-flex items-center gap-1 rounded-full bg-sunken py-0.5 pr-1 pl-1.5">
      <span className="font-mono text-2xs text-ink-2">{traceId}</span>
      <select
        aria-label={`Move ${traceId}`}
        className="h-5 w-5 cursor-pointer appearance-none rounded-full bg-transparent text-center text-2xs text-ink-3 hover:bg-surface"
        value=""
        onChange={(e) =>
          onEdit([
            { op: "move_trace", trace_id: traceId, from: item.id, to: e.target.value === "-" ? "" : e.target.value },
          ])
        }
      >
        <option value="">⋯</option>
        {b.items
          .filter((x) => x.id !== item.id && !x.issue)
          .map((x) => (
            <option key={x.id} value={x.id}>
              Move to {x.title}
            </option>
          ))}
        <option value="-">Take out of every item</option>
      </select>
    </span>
  );
}

function Labels({
  b,
  item: it,
  docId,
  edit,
  onEdit,
}: {
  b: Breakdown;
  item: WorkItem;
  docId: string;
  edit: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
}) {
  const [adding, setAdding] = useState(false);
  const labels = useQuery({
    ...listBreakdownLabelsOptions({ path: { docId }, query: { item: it.id } }),
    enabled: adding && !!b.target,
  });
  const have = new Set(it.labels.map((l) => l.id));
  return (
    <Field
      label="Labels"
      hint={
        it.labels.some((l) => l.suggested) ? "A suggested label quotes the sentence that gives its reason." : undefined
      }
    >
      <div className="flex flex-wrap items-center gap-1.5">
        {it.labels.length === 0 ? <span className="text-xs text-ink-3">None</span> : null}
        {it.labels.map((l) => (
          <span
            key={l.id}
            title={
              l.quote
                ? `“${l.quote}” — ${(l.heading_path ?? []).join(" › ")}`
                : l.locked
                  ? "Site label: every pushed issue gets it."
                  : undefined
            }
            className={clsx(
              "inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs",
              l.locked
                ? "border-line bg-sunken text-ink-3"
                : l.suggested
                  ? "border-accent/40 text-ink"
                  : "border-line text-ink",
            )}
          >
            {l.suggested ? <Sparkles aria-hidden className="size-3 text-accent" /> : null}
            {l.name}
            {edit && !l.locked ? (
              <button
                type="button"
                aria-label={`Remove ${l.name}`}
                className="text-ink-3 hover:text-ink"
                onClick={() => onEdit([{ op: "remove_label", item: it.id, label_id: l.id }])}
              >
                <X className="size-3" />
              </button>
            ) : null}
          </span>
        ))}
        {edit && b.target ? (
          adding ? (
            <select
              aria-label="Add a label"
              autoFocus
              className={small}
              value=""
              onBlur={() => setAdding(false)}
              onChange={(e) => {
                const l = labels.data?.items.find((x) => x.id === e.target.value);
                if (l) onEdit([{ op: "add_label", item: it.id, label: { id: l.id, name: l.name } }]);
                setAdding(false);
              }}
            >
              <option value="">{labels.isPending ? "Reading the labels…" : "Pick a label…"}</option>
              {(labels.data?.items ?? [])
                .filter((l) => !have.has(l.id))
                .map((l) => (
                  <option key={l.id} value={l.id}>
                    {l.group ? `${l.group}: ` : ""}
                    {l.name}
                  </option>
                ))}
            </select>
          ) : (
            <Button size="sm" variant="ghost" onClick={() => setAdding(true)}>
              Add
            </Button>
          )
        ) : null}
      </div>
      {labels.isError ? <ErrorState message={problemMessage(labels.error)} /> : null}
    </Field>
  );
}

function AssigneeField({
  b,
  item: it,
  docId,
  edit,
  onEdit,
}: {
  b: Breakdown;
  item: WorkItem;
  docId: string;
  edit: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const list = useQuery({
    ...listBreakdownAssigneesOptions({ path: { docId }, query: { query: query || undefined, item: it.id } }),
    enabled: open && !!b.target,
  });
  const who = it.effective_assignee;
  return (
    <Field
      label="Assignee"
      hint={
        b.target?.tracker === "linear" ? "An agent becomes the issue's delegate, which starts its session." : undefined
      }
    >
      <div className="flex flex-wrap items-center gap-2 text-sm">
        {who ? (
          <span className="inline-flex items-center gap-1">
            {who.kind === "agent" ? <Bot aria-hidden className="size-3.5" /> : null}
            {who.name}
            {it.assignee ? "" : <span className="text-xs text-ink-3">(epic default)</span>}
          </span>
        ) : (
          <span className="text-xs text-ink-3">Nobody</span>
        )}
        {edit && b.target ? (
          <Button size="sm" variant="ghost" onClick={() => setOpen(!open)}>
            {open ? "Done" : "Change"}
          </Button>
        ) : null}
        {edit && it.assignee ? (
          <Button size="sm" variant="ghost" onClick={() => onEdit([{ op: "set_assignee", item: it.id }])}>
            Clear
          </Button>
        ) : null}
      </div>
      {open ? (
        <div className="mt-2 rounded-md border border-line">
          <Input
            aria-label="Find a person or an agent"
            className="rounded-b-none border-0 border-b"
            placeholder="Find a person or an agent"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
          {list.isError ? <ErrorState message={problemMessage(list.error)} /> : null}
          <ul className="max-h-48 overflow-y-auto py-1">
            {(list.data?.items ?? []).map((a) => (
              <li key={a.id}>
                <button
                  type="button"
                  className="flex w-full items-center gap-2 px-2.5 py-1 text-left text-sm hover:bg-sunken"
                  onClick={() => {
                    onEdit([{ op: "set_assignee", item: it.id, assignee: a }]);
                    setOpen(false);
                  }}
                >
                  {a.kind === "agent" ? (
                    <Bot aria-hidden className="size-3.5 text-ink-2" />
                  ) : (
                    <span className="size-3.5" />
                  )}
                  {a.name}
                  {a.kind === "agent" ? <span className="text-2xs text-ink-3">agent</span> : null}
                  {it.assignee?.id === a.id ? <Check aria-hidden className="ml-auto size-3.5" /> : null}
                </button>
              </li>
            ))}
            {list.data && list.data.items.length === 0 ? (
              <li className="px-2.5 py-1 text-xs text-ink-3">Nobody matches.</li>
            ) : null}
          </ul>
        </div>
      ) : null}
    </Field>
  );
}

// Restructure splits, merges and moves the item, in place.
function Restructure({
  b,
  item: it,
  busy,
  onEdit,
}: {
  b: Breakdown;
  item: WorkItem;
  busy: boolean;
  onEdit: (ops: BreakdownOp[]) => void;
}) {
  const [split, setSplit] = useState<string[]>([]);
  const targets = b.items.filter((x) => x.id !== it.id && !x.issue);
  return (
    <Field label="Structure">
      <div className="space-y-2 text-sm">
        {it.trace_ids.length > 1 ? (
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-ink-2">Split out</span>
            {it.trace_ids.map((t) => (
              <label key={t} className="flex items-center gap-1 font-mono text-2xs">
                <input
                  type="checkbox"
                  className="accent-[var(--color-accent)]"
                  checked={split.includes(t)}
                  onChange={(e) => setSplit(e.target.checked ? [...split, t] : split.filter((x) => x !== t))}
                />
                {t}
              </label>
            ))}
            <Button
              size="sm"
              disabled={busy || split.length === 0 || split.length === it.trace_ids.length}
              onClick={() => {
                onEdit([{ op: "split", item: it.id, trace_ids: split }]);
                setSplit([]);
              }}
            >
              Split
            </Button>
          </div>
        ) : null}
        <div className="flex flex-wrap items-center gap-2">
          {targets.length ? (
            <select
              aria-label="Merge into"
              className={small}
              value=""
              disabled={busy}
              onChange={(e) => e.target.value && onEdit([{ op: "merge", item: it.id, into: e.target.value }])}
            >
              <option value="">Merge into…</option>
              {targets.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.title}
                </option>
              ))}
            </select>
          ) : null}
          {b.epics.length > 1 ? (
            <select
              aria-label="Move to epic"
              className={small}
              value={it.epic}
              disabled={busy}
              onChange={(e) => onEdit([{ op: "move_item", item: it.id, epic: e.target.value }])}
            >
              {b.epics.map((e) => (
                <option key={e.id} value={e.id}>
                  {e.title}
                </option>
              ))}
            </select>
          ) : null}
          {it.trace_ids.length === 0 ? (
            <Button
              size="sm"
              variant="ghost"
              disabled={busy}
              onClick={() => onEdit([{ op: "remove_item", item: it.id }])}
            >
              Remove the item
            </Button>
          ) : null}
        </div>
      </div>
    </Field>
  );
}

function CopyPrompt({ prompt }: { prompt: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <Button
      size="sm"
      icon={copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
      title={prompt}
      onClick={() => {
        void navigator.clipboard?.writeText(prompt).then(() => {
          setCopied(true);
          setTimeout(() => setCopied(false), 1500);
        });
      }}
    >
      {copied ? "Copied" : "Copy prompt"}
    </Button>
  );
}

// Comment opens a thread on the section the item quotes: a reviewer comments, and the author
// answers in the doc's threads.
function Comment({ docId, item }: { docId: string; item: WorkItem }) {
  const [body, setBody] = useState("");
  const open = useMutation({ ...openBundleThreadMutation(), onSuccess: () => setBody("") });
  const path = item.criteria.find((c) => !c.doc)?.heading_path ?? item.heading_path;
  return (
    <Field label="Comment" hint="The comment opens a thread on the section the item quotes.">
      <Textarea
        aria-label="Comment"
        rows={3}
        className="font-sans text-sm"
        value={body}
        onChange={(e) => setBody(e.target.value)}
      />
      <div className="mt-2 flex items-center gap-2">
        <Button
          size="sm"
          icon={<MessageSquare className="size-3.5" />}
          disabled={!body.trim() || open.isPending}
          onClick={() =>
            open.mutate({
              path: { docId },
              body: {
                anchor_kind: "section",
                anchor: { heading_path: path },
                addressed_to: "humans",
                title: `Work item ${item.id}: ${item.title}`,
                body: body.trim(),
              },
            })
          }
        >
          Comment
        </Button>
        {open.isSuccess ? <span className="text-xs text-ok">Sent.</span> : null}
      </div>
      {open.error ? <ErrorState message={problemMessage(open.error)} /> : null}
    </Field>
  );
}
