import { useMutation, useQueryClient } from "@tanstack/react-query";
import { clsx } from "clsx";
import { ExternalLink, GitPullRequestArrow } from "lucide-react";
import { useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { Input, Label } from "@/components/ui/input";
import { ErrorState } from "@/components/ui/states";
import type { SpecDoc } from "@/lib/api";
import { discardDraftMutation, getSpecDocOptions, publishBundleMutation } from "@/lib/api/@tanstack/react-query.gen";
import { problemMessage } from "@/lib/problem";
import { WriteError } from "./connect-github";

// publishKey keeps the commit message while the person connects GitHub, so the publish goes
// on when GitHub sends them back.
const publishKey = "speccy.publish";

// GitHubControl shows where a GitHub bundle comes from, and publishes its draft as a pull
// request (REQ-123). Speccy never changes the branch itself.
export function GitHubControl({ bundle, canEdit }: { bundle: SpecDoc; canEdit: boolean }) {
  const gh = bundle.github;
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [message, setMessage] = useState("");
  const done = () => qc.invalidateQueries({ queryKey: getSpecDocOptions({ path: { docId: bundle.id } }).queryKey });
  const publish = useMutation({ ...publishBundleMutation(), onSuccess: done });
  // Back from the GitHub link: open the dialog and publish with the kept message.
  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    if (params.get("publish") !== "1") return;
    params.delete("publish");
    const rest = params.toString();
    history.replaceState(null, "", window.location.pathname + (rest ? `?${rest}` : "") + window.location.hash);
    let kept = "";
    try {
      kept = sessionStorage.getItem(publishKey) ?? "";
      sessionStorage.removeItem(publishKey);
    } catch {
      // Storage can be blocked; the default message applies.
    }
    setMessage(kept);
    setOpen(true);
    publish.mutate({ path: { docId: bundle.id }, body: { message: kept || undefined } });
    // Runs once, on the return from GitHub.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const back = () => {
    try {
      sessionStorage.setItem(publishKey, message);
    } catch {
      // Storage can be blocked; the default message applies.
    }
    const params = new URLSearchParams(window.location.search);
    params.set("publish", "1");
    return `${window.location.pathname}?${params.toString()}${window.location.hash}`;
  };
  const discard = useMutation({
    ...discardDraftMutation(),
    onSuccess: () => {
      done();
      setOpen(false);
    },
  });
  if (!gh) return null;
  const where = gh.pull
    ? `${gh.repo} · pull request #${gh.pull.number} · ${gh.pull.state}`
    : `${gh.repo} · ${gh.branch}${gh.path === "." ? "" : ` · ${gh.path}`}`;
  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        title={where}
        className={clsx(
          "inline-flex h-7 items-center gap-1.5 rounded-md border px-2 text-xs font-medium",
          gh.draft ? "border-warn/40 bg-warn-soft text-warn" : "border-line-strong bg-surface text-ink hover:bg-sunken",
        )}
      >
        <GitPullRequestArrow aria-hidden className="size-3.5" />
        <span className="hidden sm:inline">
          {gh.read_only
            ? "Read-only"
            : gh.draft
              ? gh.pr_url
                ? "PR open"
                : "Unpublished"
              : gh.pull
                ? `PR #${gh.pull.number}`
                : "GitHub"}
        </span>
        <span className="sr-only sm:hidden">GitHub</span>
      </button>
      <Dialog
        open={open}
        onOpenChange={(o) => {
          setOpen(o);
          if (!o) publish.reset();
        }}
        title={gh.draft ? "Publish the changes" : "From GitHub"}
        description={where}
      >
        <div className="space-y-3 text-sm">
          {gh.read_only ? (
            <p className="rounded-md border border-line bg-sunken px-2.5 py-2 text-ink">
              {gh.read_only === "closed"
                ? "The pull request closed without a merge. Nobody can edit or review this doc any more. Its reviews and threads stay."
                : "The pull request merged, and another bundle holds this doc on the base branch. Nobody can edit or review this one any more."}
              {gh.moved_to ? (
                <>
                  {" "}
                  <a href={`/docs/${gh.moved_to}`} className="text-accent underline">
                    Open the doc on {gh.pull?.base_branch ?? "the base branch"}
                  </a>
                  .
                </>
              ) : null}
            </p>
          ) : null}
          {gh.pull ? (
            <p>
              <a
                href={gh.pull.url}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-accent underline"
              >
                Pull request #{gh.pull.number}: {gh.pull.title} <ExternalLink aria-hidden className="size-3.5" />
              </a>
              <span className="block text-xs text-ink-2">
                By {gh.pull.author}.{" "}
                {gh.pull.state === "merged"
                  ? `Merged into ${gh.pull.base_branch}; Speccy reads that branch now.`
                  : `${gh.pull.head_branch} into ${gh.pull.base_branch}.`}
              </span>
            </p>
          ) : null}
          {gh.read_only ? null : !gh.draft ? (
            <p className="text-ink-2">
              This bundle matches GitHub. An edit here stays unpublished until you open a pull request.
            </p>
          ) : gh.pr_number ? (
            <p className="text-ink-2">
              This bundle has changes that are not on GitHub. Update adds a commit to pull request #{gh.pr_number}.
              Commits that others made on that pull request come into the draft first.
            </p>
          ) : (
            <p className="text-ink-2">
              This bundle has changes that are not on GitHub. Publish opens a pull request into {gh.branch}. The branch
              changes only when someone merges it.
            </p>
          )}
          {gh.ahead ? (
            <p className="rounded-md border border-warn/40 bg-warn-soft px-2.5 py-2 text-xs text-ink">
              GitHub changed after these edits started. The pull request may show conflicts, or you can discard the
              edits and take GitHub's text.
            </p>
          ) : null}
          {gh.pr_url ? (
            <p>
              <a
                href={gh.pr_url}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-accent underline"
              >
                Open the pull request <ExternalLink aria-hidden className="size-3.5" />
              </a>
            </p>
          ) : null}
          {publish.data ? (
            <p className="text-ok">
              {publish.data.updated ? "Updated" : "Opened"}{" "}
              <a href={publish.data.pr_url} target="_blank" rel="noreferrer" className="underline">
                pull request #{publish.data.pr_number}
              </a>
              .
            </p>
          ) : null}
          {gh.draft && canEdit && !publish.data ? (
            <form
              className="space-y-3"
              onSubmit={(e) => {
                e.preventDefault();
                publish.mutate({ path: { docId: bundle.id }, body: { message: message || undefined } });
              }}
            >
              <div>
                <Label htmlFor="pr-message">
                  {gh.pr_number ? "Commit message" : "Commit message and pull request title"}
                </Label>
                <Input
                  id="pr-message"
                  value={message}
                  onChange={(e) => setMessage(e.target.value)}
                  placeholder={`Update ${bundle.title}`}
                />
              </div>
              {publish.isError ? <WriteError error={publish.error} back={back()} /> : null}
              {discard.isError ? <ErrorState message={problemMessage(discard.error)} /> : null}
              <div className="flex justify-between gap-2">
                <Button
                  onClick={() => {
                    if (
                      window.confirm(
                        "Discard the unpublished changes? The text from GitHub becomes current again, as a new version.",
                      )
                    )
                      discard.mutate({ path: { docId: bundle.id } });
                  }}
                  disabled={discard.isPending}
                >
                  Discard the changes
                </Button>
                <div className="flex flex-wrap justify-end gap-2">
                  {gh.pr_number ? (
                    <Button
                      onClick={() =>
                        publish.mutate({
                          path: { docId: bundle.id },
                          body: { message: message || undefined, new_pull_request: true },
                        })
                      }
                      disabled={publish.isPending}
                    >
                      Open a new pull request
                    </Button>
                  ) : null}
                  <Button type="submit" variant="primary" disabled={publish.isPending}>
                    {publish.isPending
                      ? "Publishing"
                      : gh.pr_number
                        ? `Update pull request #${gh.pr_number}`
                        : "Open a pull request"}
                  </Button>
                </div>
              </div>
            </form>
          ) : null}
        </div>
      </Dialog>
    </>
  );
}
