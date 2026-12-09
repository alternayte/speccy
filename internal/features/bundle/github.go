package bundle

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/speccy/db/dbtype"
	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/engine/merge3"
	"github.com/alternayte/speccy/internal/features/version"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/source"
	"github.com/alternayte/speccy/internal/source/github"
	"github.com/alternayte/speccy/internal/source/local"
	"github.com/alternayte/speccy/internal/store"
)

// KindGitHub is a bundle read from a GitHub repo (REQ-123).
const KindGitHub = "github"

// GitHubUser is created_by for versions read from GitHub.
const GitHubUser = "github"

// githubRef is source_ref for a GitHub bundle. The bundle's current version is a draft when it
// is not the published version: the version that matches GitHub.
type githubRef struct {
	Source    uuid.UUID `json:"source_id"`
	Dir       string    `json:"dir"`
	File      string    `json:"file,omitempty"`
	Profile   string    `json:"profile,omitempty"` // the mapped profile of a single-file bundle
	Commit    string    `json:"commit"`            // the commit of the published version
	Published uuid.UUID `json:"published_version_id"`
	// Ahead is set when GitHub changed while the bundle has a draft.
	Ahead    bool   `json:"ahead,omitempty"`
	PR       string `json:"pr_url,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
	// PRBranch is the branch of that pull request, PRHead the commit Speccy last put on it, and
	// PRVersion the version that commit holds (docs/specs/publish-updates-pull-request.md).
	PRBranch  string    `json:"pr_branch,omitempty"`
	PRHead    string    `json:"pr_head,omitempty"`
	PRVersion uuid.UUID `json:"pr_version_id,omitempty"`
	// ReadOnly is why nobody can edit or review the doc of a pull request source any more, and
	// MovedTo the spec doc that holds it on the base branch after a merge.
	ReadOnly string    `json:"read_only,omitempty"`
	MovedTo  uuid.UUID `json:"moved_to,omitempty"`
}

// updatable is the number of the pull request that Publish may add a commit to, or 0. A pull
// request from before Speccy kept its branch gets a new one.
func updatable(r githubRef) int {
	if r.PRBranch == "" || r.PRVersion == uuid.Nil {
		return 0
	}
	return r.PRNumber
}

// clearPR forgets the pull request: it merged, or the draft it held is gone.
func (r *githubRef) clearPR() {
	r.PR, r.PRNumber, r.PRBranch, r.PRHead, r.PRVersion = "", 0, "", "", uuid.Nil
}

// GitHubState is what the app shows of a GitHub bundle.
type GitHubState struct {
	Repo, Branch, Path string
	Draft, Ahead       bool
	PR                 string
	// PRNumber is the pull request Publish adds a commit to, or 0.
	PRNumber int
	// Pull is the pull request a pull request source follows, or nil.
	Pull     *api.PullInfo
	ReadOnly string
	MovedTo  uuid.UUID
}

// GitHubStateOf returns the GitHub state of b, or false for another source.
func GitHubStateOf(ctx context.Context, q store.Querier, b pgdb.SpecDoc) (GitHubState, bool) {
	if b.SourceKind != KindGitHub {
		return GitHubState{}, false
	}
	var ref githubRef
	_ = json.Unmarshal(b.SourceRef, &ref)
	src, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: b.WorkspaceID, ID: ref.Source})
	if err != nil {
		return GitHubState{}, false
	}
	return GitHubState{Repo: src.Repo, Branch: src.Branch, Path: src.Path, Draft: b.CurrentVersionID.UUID != ref.Published,
		Ahead: ref.Ahead, PR: ref.PR, PRNumber: updatable(ref), Pull: pullInfo(src), ReadOnly: ref.ReadOnly, MovedTo: ref.MovedTo}, true
}

// blobCache keeps GitHub blobs by their SHA, so a sync fetches only new content.
type blobCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (c *blobCache) get(sha string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.m[sha]
	return b, ok
}

func (c *blobCache) put(sha string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string][]byte{}
	}
	c.m[sha] = b
}

// github returns the client for a source's host. Local mode takes the token from the machine's
// gh login, and hosted mode from the workspace connection (REQ-129).
func (s *Service) github(ctx context.Context, apiURL string) (*github.Client, error) {
	if s.GitHub == nil {
		return nil, kernel.Invalid("github_unavailable", "Speccy has no way to reach GitHub here.")
	}
	return s.GitHub(ctx, apiURL)
}

// githubAs returns the client that writes a doc change for the person of ctx.
func (s *Service) githubAs(ctx context.Context, apiURL string) (*github.Client, error) {
	if s.GitHubAs == nil {
		return s.github(ctx, apiURL)
	}
	return s.GitHubAs(ctx, apiURL, kernel.ActorFrom(ctx).UserID)
}

// SyncRepo reads the sources of one repo and branch, after GitHub said that it changed. A push
// webhook calls it, so a source does not wait for the next poll.
func (s *Service) SyncRepo(ctx context.Context, repo, branch string) {
	srcs, err := s.DB.Queries().ListGithubSourcesOfRepo(ctx, pgdb.ListGithubSourcesOfRepoParams{WorkspaceID: s.Workspace, Repo: repo})
	if err != nil {
		slog.WarnContext(ctx, "a GitHub webhook could not list its sources", "repo", repo, "err", err)
		return
	}
	for _, src := range srcs {
		// A closed pull request source syncs no more; its webhook reopens it.
		if src.Branch != branch || src.PullState == PullClosed {
			continue
		}
		if err := s.SyncSource(ctx, src.ID, false); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "sync of a GitHub source after a webhook failed", "repo", src.Repo, "branch", src.Branch, "err", err)
		}
	}
}

// SyncGitHub reads every GitHub source. A source that fails keeps its error for the app.
func (s *Service) SyncGitHub(ctx context.Context) error {
	srcs, err := s.DB.Queries().ListGithubSources(ctx, s.Workspace)
	if err != nil {
		return err
	}
	for _, src := range srcs {
		if src.PullState == PullClosed {
			continue // a closed pull request: the webhook or a person syncs it again
		}
		if err := s.SyncSource(ctx, src.ID, false); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "sync of a GitHub source failed", "repo", src.Repo, "branch", src.Branch, "err", err)
		}
	}
	return nil
}

// WatchGitHub syncs the GitHub sources once at start, then every interval until ctx ends, in
// local mode and in hosted mode (#68). The token has no webhooks (DEC-019), so Speccy polls. A
// source that has no bundles yet, or whose last sync failed, is tried again like any other.
func (s *Service) WatchGitHub(ctx context.Context, interval time.Duration) {
	_ = s.SyncGitHub(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		_ = s.SyncGitHub(ctx)
	}
}

// SyncSource reads the source's branch and records a version for each bundle that changed on
// GitHub. force reads the tree even when the branch has not moved.
func (s *Service) SyncSource(ctx context.Context, id uuid.UUID, force bool) error {
	q := s.DB.Queries()
	src, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.NotFound("source_not_found", "No GitHub source has this ID.")
	}
	if err != nil {
		return err
	}
	// Every failure is stored on the source, so the app shows it and not the log alone (#68).
	fail := func(err error) error {
		_ = q.SetGithubSourceSynced(ctx, pgdb.SetGithubSourceSyncedParams{ID: src.ID, HeadCommit: src.HeadCommit,
			SyncedAt: sql.NullTime{Time: time.Now().UTC(), Valid: true}, Error: sentence(err.Error())})
		return err
	}
	c, err := s.github(ctx, src.ApiUrl)
	if err != nil {
		return fail(err)
	}
	var commit, tree string
	var changed []string
	if isPull(src) {
		head, err := s.readPull(ctx, c, &src)
		if err != nil {
			return fail(err)
		}
		if head.stop {
			return s.afterChange(ctx)
		}
		commit, tree, changed = head.commit, head.tree, head.changed
		// A reply needs no new commit.
		if err := s.syncReplies(ctx, c, src); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "the replies of a pull request were not read", "repo", src.Repo, "pull", src.Pull, "err", err)
		}
		if err := s.pullAuthors(ctx, src); err != nil {
			return fail(err)
		}
	} else if commit, tree, err = c.Head(ctx, src.Repo, src.Branch); err != nil {
		return fail(err)
	}
	if commit == src.HeadCommit && src.Error == "" && !force {
		return nil
	}
	entries, truncated, err := c.Tree(ctx, src.Repo, tree)
	if err != nil {
		return fail(err)
	}
	if truncated {
		return fail(fmt.Errorf("the repo tree is too large for the GitHub API. Point the source at a smaller folder"))
	}
	tfs := github.NewTreeFS(entries, func(p string) bool {
		// The sidecars sit at the root of the repo, outside the source's path (DEC-009).
		return p == source.RepoConfigFile || source.IsSidecar(p) || readable(src, p)
	}, func(e github.Entry) ([]byte, error) {
		if b, ok := s.blobs.get(e.SHA); ok {
			return b, nil
		}
		b, err := c.Blob(ctx, src.Repo, e.SHA)
		if err == nil {
			s.blobs.put(e.SHA, b)
		}
		return b, err
	})
	cfg := source.RepoConfig{}
	rawCfg, err := fs.ReadFile(tfs, source.RepoConfigFile)
	if err == nil {
		if cfg, err = source.ParseRepoConfig(rawCfg); err != nil {
			return fail(fmt.Errorf("%s in the repo is not valid: %w", source.RepoConfigFile, err))
		}
	}
	// A review of a spec doc of this source reads its link patterns, link rules and adoption
	// from the repo's file, not from a served folder.
	if err := q.SetGithubSourceRepoConfig(ctx, pgdb.SetGithubSourceRepoConfigParams{ID: src.ID, RepoConfig: string(rawCfg)}); err != nil {
		return err
	}
	// REQ-133: the types a person accepted in the app, for the docs the repo names none for.
	// The repo wins, so a path the repo now maps drops its row. repoCfg is the repo's own
	// answer, without the mappings Speccy adds, so a doc does not look mapped to itself.
	repoCfg := cfg
	adopted, err := s.DB.Queries().ListAdoptedTypes(ctx, src.ID)
	if err != nil {
		return err
	}
	for _, a := range adopted {
		if key, ok := cfg.MappedProfile(a.Path); ok && key != "" {
			if err := s.DB.Queries().DeleteAdoptedType(ctx, pgdb.DeleteAdoptedTypeParams{SourceID: src.ID, Path: a.Path}); err != nil {
				return err
			}
			continue
		}
		cfg.Map = append(cfg.Map, source.Mapping{Glob: a.Path, Profile: a.Profile})
	}
	// A bundle carries the files its doc references above its folder, from anywhere in the
	// repo. The full tree reads a file only when the carry asks for it.
	full := github.NewTreeFS(entries, func(string) bool { return true }, func(e github.Entry) ([]byte, error) {
		if b, ok := s.blobs.get(e.SHA); ok {
			return b, nil
		}
		b, err := c.Blob(ctx, src.Repo, e.SHA)
		if err == nil {
			s.blobs.put(e.SHA, b)
		}
		return b, err
	})
	scan, err := local.FromFS(tfs).WithRepo(full).Scan(cfg)
	if err != nil {
		return fail(err)
	}
	taken, err := s.applyGitHubScan(ctx, src, commit, cfg, scan, tfs)
	if err != nil {
		return fail(err)
	}
	// The files the scan passed over, so the app lists them with no second read of the tree. For
	// a pull request, the markdown files it changes that no one picked.
	skipped := SkippedUnder(src, scan)
	if isPull(src) {
		skipped = nil
		docs := pullDocs(src)
		for _, p := range changed {
			if !docs[p] {
				skipped = append(skipped, p)
			}
		}
	}
	skippedJSON, _ := json.Marshal(nonNilPaths(skipped))
	if err := q.SetGithubSourceSkipped(ctx, pgdb.SetGithubSourceSkippedParams{ID: src.ID, Skipped: dbtype.JSON(skippedJSON)}); err != nil {
		return err
	}
	// A doc that gained its own type in the repo no longer needs the row in Speccy.
	if err := s.dropAdoptedWithType(ctx, src, repoCfg, tfs); err != nil {
		return err
	}
	// A repo is other people's tree: Speccy writes no type into it. It says which files need
	// one, instead of finding nothing in silence.
	if err := noBundleHere(src, scan); err != nil && !isPull(src) {
		return fail(err)
	}
	// A doc another source already holds makes no bundle here. Say so: a person who accepted a
	// type for it would otherwise read "accepted" and find nothing.
	if len(taken) > 0 {
		return fail(alreadyHeld(taken))
	}
	if err := q.SetGithubSourceSynced(ctx, pgdb.SetGithubSourceSyncedParams{ID: src.ID, HeadCommit: commit,
		SyncedAt: sql.NullTime{Time: time.Now().UTC(), Valid: true}}); err != nil {
		return err
	}
	if isPull(src) {
		// A bundle the scan made just now gets its author.
		if err := s.pullAuthors(ctx, src); err != nil {
			return err
		}
	}
	return s.afterChange(ctx)
}

// applyGitHubScan writes the bundles of a scan. It returns the docs it did not take, because a
// bundle of that slug belongs to another source: a person who accepted a type must not be told
// it worked while nothing appears.
func (s *Service) applyGitHubScan(ctx context.Context, src pgdb.GithubSource, commit string, cfg source.RepoConfig, scan *local.Scan, tfs fs.FS) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var taken []string
	now := time.Now().UTC()
	message := "From GitHub " + short(commit)
	found := map[string]bool{}
	// A doc that another source holds on the same branch makes no second bundle, such as the
	// doc of a merged pull request source.
	held, err := s.heldElsewhere(ctx, s.DB.Queries(), src)
	if err != nil {
		return nil, err
	}
	folderTitle := s.folderTitle
	if isPull(src) {
		folderTitle = func(slug string) string { return fmt.Sprintf("%s · PR #%d", s.folderTitle(slug), src.Pull) }
	}
	for _, fb := range scan.Bundles {
		if !bundleOfSource(src, fb) {
			continue
		}
		repoPath := path.Join(fb.Dir, fb.Main.Path)
		if isPull(src) {
			fb.Slug, fb.Folder = pullSlug(fb.Slug, src.Pull), pullSlug(fb.Folder, src.Pull)
		}
		found[fb.Slug] = true
		if h, ok := held[repoPath]; ok {
			// A merged pull request source holds the doc with its history: a branch source of
			// the same branch makes no second bundle, and says nothing.
			if h.pull && !isPull(src) {
				continue
			}
			if b, err := s.DB.Queries().GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: fb.Slug}); err == nil {
				var ref githubRef
				_ = json.Unmarshal(b.SourceRef, &ref)
				if ref.Source == src.ID && ref.ReadOnly != "" {
					continue // a read-only doc of this source keeps its last version
				}
			}
			taken = append(taken, repoPath)
			continue
		}
		// The sidecar of the main doc travels with the bundle, so a waiver merged in the repo
		// reaches the app, and a publish writes it back to the root (DEC-009).
		if raw, err := fs.ReadFile(tfs, source.SidecarPath(path.Join(fb.Dir, fb.Main.Path))); err == nil {
			fb.Files = append(fb.Files, source.File{Path: source.SidecarPath(fb.Main.Path), Content: raw})
			source.Sort(fb.Files)
		}
		mapped := ""
		if fb.File != "" {
			mapped, _ = cfg.MappedProfile(path.Join(fb.Dir, fb.File))
		}
		err := s.DB.InTx(ctx, func(tx store.Tx) error {
			q := tx.Queries()
			var ref githubRef
			if b, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: fb.Slug}); err == nil {
				_ = json.Unmarshal(b.SourceRef, &ref)
				if b.SourceKind != KindGitHub {
					taken = append(taken, repoPath)
					return nil
				}
				if ref.Source == src.ID && ref.ReadOnly != "" {
					return nil // read-only: the doc keeps its last version
				}
				if ref.Source != src.ID {
					// A spec doc of a source that is gone comes back with its history when a
					// source reads its folder again (#67). A live source keeps its own docs.
					_, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: ref.Source})
					if err == nil {
						taken = append(taken, repoPath)
						return nil
					}
					if !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					ref.Source = src.ID
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			folderRef, _ := json.Marshal(githubRef{Source: src.ID, Dir: fb.Dir})
			folder, err := s.ensureBundle(ctx, q, fb.Folder, folderTitle(fb.Folder), KindGitHub, dbtype.JSON(folderRef), now)
			if err != nil {
				return err
			}
			if ref.Source == uuid.Nil {
				ref = githubRef{Source: src.ID, Dir: fb.Dir, File: fb.File, Profile: mapped}
			}
			raw, _ := json.Marshal(ref)
			b, isNew, err := s.ensureSpecDoc(ctx, q, folder, fb.Slug, fb.Main, KindGitHub, dbtype.JSON(raw), now)
			if err != nil {
				return err
			}
			_ = json.Unmarshal(b.SourceRef, &ref)
			switch {
			case isNew && isPull(src):
				// The person who raised the pull request owns the doc. The person who pasted its
				// URL reviews it (docs/specs/pr-source-and-github-review.md).
				if err := q.InsertSpecDocReviewer(ctx, pgdb.InsertSpecDocReviewerParams{SpecDocID: b.ID, UserID: src.CreatedBy}); err != nil {
					return err
				}
			case isNew:
				// The admin who added the source is the author of its bundles (SDD §3).
				if err := q.InsertBundleAuthor(ctx, pgdb.InsertBundleAuthorParams{BundleID: folder.ID, UserID: src.CreatedBy}); err != nil {
					return err
				}
			}
			draft := b.CurrentVersionID.Valid && b.CurrentVersionID.UUID != ref.Published
			if !draft {
				v, _, err := version.Record(ctx, tx, version.Change{Bundle: b, Files: fb.Files, Refs: scanRefs(fb), Title: s.title(fb.Main, fb.Slug),
					Profile: fb.Main.Frontmatter.Type, MainDoc: fb.Main.Path, CreatedBy: GitHubUser, Message: message})
				if err != nil {
					return err
				}
				ref.Published, ref.Commit, ref.Ahead = v.ID, commit, false
				ref.clearPR()
			} else {
				current, err := version.Files(ctx, q, b.CurrentVersionID.UUID)
				if err != nil {
					return err
				}
				published, err := version.Files(ctx, q, ref.Published)
				if err != nil {
					return err
				}
				switch {
				case sameFiles(current, fb.Files):
					// The draft reached GitHub, for example through its pull request.
					ref.Published, ref.Commit, ref.Ahead = b.CurrentVersionID.UUID, commit, false
					ref.clearPR()
				case !sameFiles(published, fb.Files):
					ref.Ahead = true
				}
			}
			ref.Profile = mapped
			raw, _ = json.Marshal(ref)
			return q.SetSpecDocSourceRef(ctx, pgdb.SetSpecDocSourceRefParams{ID: b.ID, SourceRef: dbtype.JSON(raw), UpdatedAt: now})
		})
		if err != nil {
			return taken, err
		}
	}
	existing, err := s.DB.Queries().ListSpecDocsBySource(ctx, pgdb.ListSpecDocsBySourceParams{WorkspaceID: s.Workspace, SourceKind: KindGitHub})
	if err != nil {
		return taken, err
	}
	for _, b := range existing {
		var ref githubRef
		_ = json.Unmarshal(b.SourceRef, &ref)
		if ref.Source == src.ID && !found[b.Slug] && !b.ArchivedAt.Valid {
			if err := s.DB.Queries().SetSpecDocArchived(ctx, pgdb.SetSpecDocArchivedParams{ID: b.ID,
				ArchivedAt: sql.NullTime{Time: now, Valid: true}, UpdatedAt: now}); err != nil {
				return taken, err
			}
		}
	}
	return taken, s.archiveEmptyBundles(ctx, s.DB.Queries(), KindGitHub, nil, now)
}

// underSource says whether a repo path belongs to the source: anything in its folder.
func underSource(src pgdb.GithubSource, p string) bool {
	return github.Under(p, src.Path)
}

// readable says which paths the scan may read: the files of the source's folder, or for a pull
// request source, the folders of its picked docs.
func readable(src pgdb.GithubSource, p string) bool {
	if isPull(src) {
		for _, d := range pullDirs(src) {
			if github.Under(p, d) {
				return true
			}
		}
		return false
	}
	return underSource(src, p)
}

// bundleOfSource says whether a scanned spec doc belongs to the source: its bundle folder is in
// the source's folder, or for a pull request source, it is a picked doc.
func bundleOfSource(src pgdb.GithubSource, b local.Bundle) bool {
	if isPull(src) {
		return pullDocs(src)[path.Join(b.Dir, b.Main.Path)]
	}
	return github.Under(b.Dir, src.Path)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// sameFiles reports whether two file sets have the same paths and contents.
func sameFiles(a, b []source.File) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]string{}
	for _, f := range a {
		m[f.Path] = version.Hash(f.Content)
	}
	for _, f := range b {
		if h, ok := m[f.Path]; !ok || h != version.Hash(f.Content) {
			return false
		}
	}
	return true
}

var branchUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Publish puts the bundle's draft on GitHub (REQ-123). When the doc's last Speccy pull request
// is open, and newPR is false, it adds a commit to that pull request's branch. Otherwise it
// commits to a new branch and opens a pull request into the source branch. The source branch
// itself never changes here. updated says which of the two happened.
func (s *Service) Publish(ctx context.Context, id uuid.UUID, by, message string, newPR bool) (pr github.PullRequest, updated bool, err error) {
	q := s.DB.Queries()
	b, err := version.Bundle(ctx, q, s.Workspace, id)
	if err != nil {
		return pr, false, err
	}
	if b.SourceKind != KindGitHub {
		return pr, false, kernel.Invalid("not_github", "Only a bundle from GitHub is published as a pull request.")
	}
	var ref githubRef
	_ = json.Unmarshal(b.SourceRef, &ref)
	if b.CurrentVersionID.UUID == ref.Published {
		return pr, false, kernel.Invalid("no_draft", "The bundle has no changes since it came from GitHub. Edit it first.")
	}
	src, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: ref.Source})
	if err != nil {
		return pr, false, err
	}
	c, err := s.githubAs(ctx, src.ApiUrl)
	if err != nil {
		return pr, false, err
	}
	if strings.TrimSpace(message) == "" {
		message = "Update " + b.Title
	}
	if !newPR && updatable(ref) != 0 {
		info, err := c.PullRequest(ctx, src.Repo, ref.PRNumber)
		if err != nil {
			return pr, false, kernel.Invalid("publish_failed", "Speccy cannot read pull request #%d: %s.", ref.PRNumber, strings.TrimSuffix(err.Error(), "."))
		}
		if info.State == "open" {
			pr, err := s.updatePull(ctx, c, src, b, ref, info, by, message)
			return pr, err == nil, err
		}
	}
	current, err := version.Files(ctx, q, b.CurrentVersionID.UUID)
	if err != nil {
		return pr, false, err
	}
	published, err := version.Files(ctx, q, ref.Published)
	if err != nil {
		return pr, false, err
	}
	changes := diffChanges(ref.Dir, b.DocPath, published, current)
	v, err := q.GetVersion(ctx, pgdb.GetVersionParams{SpecDocID: b.ID, ID: b.CurrentVersionID.UUID})
	if err != nil {
		return pr, false, err
	}
	branch := fmt.Sprintf("speccy/%s-v%d-%s", strings.Trim(branchUnsafe.ReplaceAllString(b.Slug, "-"), "-"), v.Number, time.Now().UTC().Format("20060102150405"))
	pr, err = c.Publish(ctx, src.Repo, src.Branch, ref.Commit, branch, message, message, pullBody(b.Title, v.Number, by, changes), changes)
	if err != nil {
		return pr, false, kernel.Invalid("publish_failed", "The pull request was not opened: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	ref.PR, ref.PRNumber, ref.PRBranch, ref.PRHead, ref.PRVersion = pr.URL, pr.Number, branch, pr.Head, v.ID
	return pr, false, s.setRef(ctx, q, b.ID, ref)
}

func pullBody(title string, number int64, by string, changes []github.Change) string {
	return fmt.Sprintf("Published from Speccy: %s, version %d, by %s.\n\nFiles: %s.", title, number, by, changedPaths(changes))
}

func (s *Service) setRef(ctx context.Context, q store.Querier, id uuid.UUID, ref githubRef) error {
	raw, _ := json.Marshal(ref)
	return q.SetSpecDocSourceRef(ctx, pgdb.SetSpecDocSourceRefParams{ID: id, SourceRef: dbtype.JSON(raw), UpdatedAt: time.Now().UTC()})
}

// updatePull adds a commit with the draft to the open pull request's branch. Commits that
// someone else put on the branch since Speccy's last push are merged into the draft first, as
// a new version; lines changed both ways stop the publish
// (docs/specs/publish-updates-pull-request.md).
func (s *Service) updatePull(ctx context.Context, c *github.Client, src pgdb.GithubSource, b pgdb.SpecDoc, ref githubRef, info github.PRInfo, by, message string) (github.PullRequest, error) {
	q := s.DB.Queries()
	pr := github.PullRequest{Number: ref.PRNumber, URL: ref.PR}
	current, err := version.Files(ctx, q, b.CurrentVersionID.UUID)
	if err != nil {
		return pr, err
	}
	pushed, err := version.Files(ctx, q, ref.PRVersion)
	if err != nil {
		return pr, err
	}
	target, onBranch, currentID := current, pushed, b.CurrentVersionID.UUID
	if info.HeadSHA != ref.PRHead {
		if onBranch, err = s.branchFiles(ctx, c, src.Repo, info.HeadSHA, ref.Dir, b.DocPath, pushed, current); err != nil {
			return pr, kernel.Invalid("publish_failed", "Speccy cannot read pull request #%d: %s.", ref.PRNumber, strings.TrimSuffix(err.Error(), "."))
		}
		merged, conflicts := mergeFiles(pushed, onBranch, current)
		if len(conflicts) > 0 {
			return pr, kernel.Conflict("pr_conflict", "Pull request #%d and this draft changed the same lines: %s. Make those lines match the pull request, or open a new pull request.",
				ref.PRNumber, strings.Join(conflicts, "; "))
		}
		if !sameFiles(merged, current) {
			v, err := s.recordMerge(ctx, b, merged, ref.PRNumber)
			if err != nil {
				return pr, err
			}
			target, currentID = merged, v.ID
		}
	}
	changes := diffChanges(ref.Dir, b.DocPath, onBranch, target)
	if len(changes) == 0 {
		if info.HeadSHA == ref.PRHead {
			return pr, kernel.Invalid("no_new_changes", "Pull request #%d already holds this draft. Edit the doc first.", ref.PRNumber)
		}
		// The draft took in the pull request's commits and adds nothing to them.
		ref.PRHead, ref.PRVersion = info.HeadSHA, currentID
		return pr, s.setRef(ctx, q, b.ID, ref)
	}
	sha, err := c.CommitOn(ctx, src.Repo, ref.PRBranch, info.HeadSHA, message, changes)
	if err != nil {
		return pr, kernel.Invalid("publish_failed", "Pull request #%d was not updated: %s. Publish again.", ref.PRNumber, strings.TrimSuffix(err.Error(), "."))
	}
	ref.PRHead, ref.PRVersion = sha, currentID
	if err := s.setRef(ctx, q, b.ID, ref); err != nil {
		return pr, err
	}
	v, err := q.GetVersion(ctx, pgdb.GetVersionParams{SpecDocID: b.ID, ID: currentID})
	if err != nil {
		return pr, err
	}
	published, err := version.Files(ctx, q, ref.Published)
	if err != nil {
		return pr, err
	}
	// The description names every file the pull request changes, as a new one does. A failed
	// edit of the description leaves the commit in place.
	_ = c.SetPullBody(ctx, src.Repo, ref.PRNumber, pullBody(b.Title, v.Number, by, diffChanges(ref.Dir, b.DocPath, published, target)))
	pr.Head = sha
	return pr, nil
}

// branchFiles reads, at commit head, each file of the bundle that Speccy pushed or holds now.
// A file the branch does not have is left out. Carried files stay as Speccy holds them.
func (s *Service) branchFiles(ctx context.Context, c *github.Client, repo, head, dir, mainDoc string, pushed, current []source.File) ([]source.File, error) {
	seen := map[string]bool{}
	var out []source.File
	for _, set := range [][]source.File{pushed, current} {
		for _, f := range set {
			if seen[f.Path] || f.Carried() {
				continue
			}
			seen[f.Path] = true
			content, ok, err := c.FileAt(ctx, repo, head, repoPathOf(dir, mainDoc, f.Path))
			if err != nil {
				return nil, err
			}
			if ok {
				g := f
				g.Content = content
				out = append(out, g)
			}
		}
	}
	return out, nil
}

// mergeFiles merges the branch and the draft against what Speccy last pushed, file by file. It
// returns each conflict as "<path> line(s) <range>".
func mergeFiles(base, branch, draft []source.File) ([]source.File, []string) {
	index := func(fs []source.File) map[string]source.File {
		m := map[string]source.File{}
		for _, f := range fs {
			m[f.Path] = f
		}
		return m
	}
	bm, brm, dm := index(base), index(branch), index(draft)
	paths := map[string]bool{}
	for _, m := range []map[string]source.File{bm, brm, dm} {
		for p := range m {
			paths[p] = true
		}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	var out []source.File
	var conflicts []string
	for _, p := range sorted {
		bf, inBase := bm[p]
		rf, inBranch := brm[p]
		df, inDraft := dm[p]
		if inDraft && df.Carried() {
			out = append(out, df)
			continue
		}
		same := func(a source.File, aok bool, b source.File, bok bool) bool {
			return aok == bok && (!aok || bytes.Equal(a.Content, b.Content))
		}
		switch {
		case same(rf, inBranch, bf, inBase): // only the draft changed it
			if inDraft {
				out = append(out, df)
			}
		case same(df, inDraft, bf, inBase) || same(df, inDraft, rf, inBranch): // only the branch changed it
			if inBranch {
				out = append(out, rf)
			}
		case !inBase || !inBranch || !inDraft:
			conflicts = append(conflicts, p+" (added or deleted on one side, changed on the other)")
		default:
			text, cs := merge3.Merge(string(bf.Content), string(df.Content), string(rf.Content))
			if len(cs) > 0 {
				for _, c := range cs {
					if c.Start == c.End {
						conflicts = append(conflicts, fmt.Sprintf("%s line %d", p, c.Start))
					} else {
						conflicts = append(conflicts, fmt.Sprintf("%s lines %d–%d", p, c.Start, c.End))
					}
				}
				continue
			}
			g := df
			g.Content = []byte(text)
			out = append(out, g)
		}
	}
	return out, conflicts
}

// recordMerge records the merged files as a new version of the doc.
func (s *Service) recordMerge(ctx context.Context, b pgdb.SpecDoc, files []source.File, number int) (pgdb.Version, error) {
	main, err := s.mainDoc(b, files)
	if err != nil {
		return pgdb.Version{}, err
	}
	var v pgdb.Version
	s.mu.Lock()
	err = s.DB.InTx(ctx, func(tx store.Tx) error {
		var err error
		v, _, err = version.Record(ctx, tx, version.Change{Bundle: b, Files: files, Title: s.title(main, b.Slug),
			Profile: main.Frontmatter.Type, MainDoc: main.Path, CreatedBy: GitHubUser,
			Message: fmt.Sprintf("Merged the commits of pull request #%d", number)})
		return err
	})
	s.mu.Unlock()
	if err != nil {
		return v, err
	}
	return v, s.afterChange(ctx)
}

// diffChanges lists the files that differ between two versions, as repo paths. The sidecar is
// the one file that does not sit under the bundle's folder: it goes to the root of the repo,
// under the main doc's repo path (DEC-009).
func diffChanges(dir, mainDoc string, from, to []source.File) []github.Change {
	repoPath := func(p string) string { return repoPathOf(dir, mainDoc, p) }
	old := map[string]string{}
	for _, f := range from {
		old[f.Path] = version.Hash(f.Content)
	}
	var out []github.Change
	seen := map[string]bool{}
	for _, f := range to {
		seen[f.Path] = true
		// A carried file belongs to the repo, and another bundle may carry the same one.
		// Speccy never writes it back.
		if f.Carried() {
			continue
		}
		if h, ok := old[f.Path]; !ok || h != version.Hash(f.Content) {
			content := f.Content
			if content == nil {
				content = []byte{}
			}
			out = append(out, github.Change{Path: repoPath(f.Path), Content: content})
		}
	}
	for _, f := range from {
		if !seen[f.Path] && !f.Carried() {
			out = append(out, github.Change{Path: repoPath(f.Path)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// repoPathOf is the repo path of a bundle file. The sidecar sits at the root of the repo.
func repoPathOf(dir, mainDoc, p string) string {
	if p == source.SidecarPath(mainDoc) {
		return source.SidecarPath(path.Join(dir, mainDoc))
	}
	return path.Join(dir, p)
}

func changedPaths(cs []github.Change) string {
	ps := make([]string, len(cs))
	for i, c := range cs {
		ps[i] = "`" + c.Path + "`"
	}
	return strings.Join(ps, ", ")
}

// DiscardDraft drops the bundle's draft: the published version becomes current again, as a new
// version. A sync then brings any newer GitHub changes.
func (s *Service) DiscardDraft(ctx context.Context, id uuid.UUID, by string) (pgdb.Version, error) {
	q := s.DB.Queries()
	b, err := version.Bundle(ctx, q, s.Workspace, id)
	if err != nil {
		return pgdb.Version{}, err
	}
	var ref githubRef
	_ = json.Unmarshal(b.SourceRef, &ref)
	if b.SourceKind != KindGitHub || b.CurrentVersionID.UUID == ref.Published {
		return pgdb.Version{}, kernel.Invalid("no_draft", "The bundle has no draft to discard.")
	}
	files, err := version.Files(ctx, q, ref.Published)
	if err != nil {
		return pgdb.Version{}, err
	}
	main, err := s.mainDoc(b, files)
	if err != nil {
		return pgdb.Version{}, err
	}
	var v pgdb.Version
	s.mu.Lock()
	err = s.DB.InTx(ctx, func(tx store.Tx) error {
		var err error
		if v, _, err = version.Record(ctx, tx, version.Change{Bundle: b, Files: files, Title: s.title(main, b.Slug),
			Profile: main.Frontmatter.Type, MainDoc: main.Path, CreatedBy: by, Message: "Discarded the draft"}); err != nil {
			return err
		}
		ref.Published = v.ID
		ref.clearPR()
		raw, _ := json.Marshal(ref)
		return tx.Queries().SetSpecDocSourceRef(ctx, pgdb.SetSpecDocSourceRefParams{ID: b.ID, SourceRef: dbtype.JSON(raw), UpdatedAt: time.Now().UTC()})
	})
	s.mu.Unlock()
	if err != nil {
		return v, err
	}
	if ref.Ahead {
		_ = s.SyncSource(ctx, ref.Source, true)
	}
	return v, s.afterChange(ctx)
}

// nonNilPaths keeps the JSON an array, never null.
func nonNilPaths(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// dropAdoptedWithType removes the accepted type of a doc that the repo now types itself, by
// the doc's own frontmatter or by a mapping in the repo's .speccy.yaml. It reads the file, not
// the scan: the scan's type comes from the mapping Speccy adds for the accepted type.
func (s *Service) dropAdoptedWithType(ctx context.Context, src pgdb.GithubSource, repoCfg source.RepoConfig, tfs fs.FS) error {
	q := s.DB.Queries()
	adopted, err := q.ListAdoptedTypes(ctx, src.ID)
	if err != nil {
		return err
	}
	for _, a := range adopted {
		byRepo := false
		if key, ok := repoCfg.MappedProfile(a.Path); ok && key != "" {
			byRepo = true
		}
		if !byRepo {
			raw, err := fs.ReadFile(tfs, a.Path)
			if err != nil {
				continue
			}
			fm, _, err := source.ReadFrontmatter(raw)
			byRepo = err == nil && fm.Type != ""
		}
		if !byRepo {
			continue
		}
		if err := q.DeleteAdoptedType(ctx, pgdb.DeleteAdoptedTypeParams{SourceID: src.ID, Path: a.Path}); err != nil {
			return err
		}
	}
	return nil
}

// SkippedUnder returns the markdown files under the source that the scan passed over.
func SkippedUnder(src pgdb.GithubSource, scan *local.Scan) []string {
	var out []string
	for _, p := range scan.Skipped {
		if underSource(src, p) {
			out = append(out, p)
		}
	}
	return out
}

// alreadyHeld names the docs another bundle holds under the same slug, and what to do about it.
func alreadyHeld(taken []string) error {
	sort.Strings(taken)
	shown := taken
	if len(shown) > 3 {
		shown = append(shown[:3:3], "and more")
	}
	return fmt.Errorf("another bundle already holds %s, so this source makes no bundle for %s. Remove the other bundle or source",
		strings.Join(shown, ", "), plural2(len(taken), "that doc", "those docs"))
}

func plural2(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// noBundleHere reports the markdown files under a source's path that name no type, when the
// source has no bundle at all.
func noBundleHere(src pgdb.GithubSource, scan *local.Scan) error {
	for _, b := range scan.Bundles {
		if bundleOfSource(src, b) {
			return nil
		}
	}
	var skipped []string
	for _, p := range scan.Skipped {
		if underSource(src, p) {
			skipped = append(skipped, p)
		}
	}
	if len(skipped) == 0 {
		return nil
	}
	if len(skipped) > 3 {
		skipped = append(skipped[:3:3], "and more")
	}
	return fmt.Errorf("no file under %s names a type, so this source has no bundle. Add \"type: <key>\" to the frontmatter of %s in the repo",
		src.Path, strings.Join(skipped, ", "))
}

// PublishMapping opens a pull request that writes the accepted types into the repo's
// .speccy.yaml (REQ-133). It writes one mapping for each folder whose accepted docs share a
// type, and one for each other doc. It changes no doc and writes no workflow.
func (s *Service) PublishMapping(ctx context.Context, id uuid.UUID, by string) (github.PullRequest, error) {
	q := s.DB.Queries()
	src, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: id})
	if err != nil {
		return github.PullRequest{}, err
	}
	adopted, err := q.ListAdoptedTypes(ctx, src.ID)
	if err != nil {
		return github.PullRequest{}, err
	}
	if len(adopted) == 0 {
		return github.PullRequest{}, kernel.Invalid("nothing_adopted", "No doc of this source has a type accepted in Speccy, so there is nothing to write.")
	}
	c, err := s.githubAs(ctx, src.ApiUrl)
	if err != nil {
		return github.PullRequest{}, err
	}
	cfg := source.RepoConfig{}
	raw, ok, err := c.FileAt(ctx, src.Repo, src.Branch, source.RepoConfigFile)
	if err != nil {
		return github.PullRequest{}, err
	}
	if ok {
		if cfg, err = source.ParseRepoConfig(raw); err != nil {
			return github.PullRequest{}, kernel.Invalid("bad_repo_config", "%s in the repo is not valid: %s.", source.RepoConfigFile, err.Error())
		}
	}
	var add []source.Mapping
	var skipped []string
	_ = json.Unmarshal(src.Skipped, &skipped)
	for _, m := range mappingsFor(adopted, skipped) {
		if key, has := cfg.MappedProfile(m.Glob); has && key == m.Profile {
			continue
		}
		add = append(add, m)
	}
	if len(add) == 0 {
		return github.PullRequest{}, kernel.Invalid("already_mapped", "The repo already maps every doc this source adopted.")
	}
	next, err := source.AddMappings(raw, add)
	if err != nil {
		return github.PullRequest{}, err
	}
	branch := fmt.Sprintf("speccy/mapping-%s", time.Now().UTC().Format("20060102150405"))
	title := fmt.Sprintf("Map %d doc%s for Speccy", len(adopted), plural(len(adopted)))
	body := fmt.Sprintf("Opened from Speccy by %s.\n\nIt adds mappings to `%s`, so the Speccy Action reads the same doc types as the app. It changes no doc.",
		by, source.RepoConfigFile)
	pr, err := c.Publish(ctx, src.Repo, src.Branch, src.HeadCommit, branch, title, title, body,
		[]github.Change{{Path: source.RepoConfigFile, Content: next}})
	if err != nil {
		return pr, kernel.Invalid("publish_failed", "The pull request was not opened: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	return pr, nil
}

// mappingsFor turns the accepted types into mappings: one glob per folder when every doc the
// scan passed over there was accepted with the same type, and one per doc otherwise. A folder
// glob would otherwise take in a doc the person left alone. skipped is every passed-over doc
// of the source.
func mappingsFor(adopted []pgdb.AdoptedType, skipped []string) []source.Mapping {
	byDir := map[string]map[string]bool{}
	accepted := map[string]bool{}
	for _, a := range adopted {
		dir := path.Dir(a.Path)
		if byDir[dir] == nil {
			byDir[dir] = map[string]bool{}
		}
		byDir[dir][a.Profile] = true
		accepted[a.Path] = true
	}
	// left counts the docs of a folder that the person did not accept.
	left := map[string]int{}
	for _, p := range skipped {
		if !accepted[p] {
			left[path.Dir(p)]++
		}
	}
	var out []source.Mapping
	seen := map[string]bool{}
	for _, a := range adopted {
		dir := path.Dir(a.Path)
		if len(byDir[dir]) == 1 && dir != "." && left[dir] == 0 {
			glob := path.Join(dir, "*.md")
			if !seen[glob] {
				seen[glob] = true
				out = append(out, source.Mapping{Glob: glob, Profile: a.Profile})
			}
			continue
		}
		if !seen[a.Path] {
			seen[a.Path] = true
			out = append(out, source.Mapping{Glob: a.Path, Profile: a.Profile})
		}
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
