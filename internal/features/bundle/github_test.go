package bundle

import (
	"context"
	"crypto/sha1" // #nosec G505 -- git object IDs, not security
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/features/profile"
	"github.com/alternayte/speccy/internal/features/version"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/source"
	"github.com/alternayte/speccy/internal/source/github"
)

// fakeGitHub is the part of the GitHub REST API that the source and publish use. Commits hold
// whole file sets; trees and blobs are derived from them.
type fakeGitHub struct {
	mu      sync.Mutex
	refs    map[string]string            // branch → commit
	commits map[string]map[string]string // commit → path → content
	blobs   map[string]string            // sha → content
	trees   map[string]map[string]string // tree sha → path → content
	pulls   []map[string]any
	parents map[string]string // commit → parent, for the commits Speccy writes
	closed  map[int]bool
}

func sha(s string) string {
	h := sha1.Sum([]byte(s)) // #nosec G401
	return hex.EncodeToString(h[:])
}

func (f *fakeGitHub) commit(files map[string]string) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "\x00" + files[k] + "\x00")
		f.blobs[sha(files[k])] = files[k]
	}
	id := sha("commit" + b.String() + fmt.Sprint(len(f.commits)))
	f.commits[id] = files
	f.trees[sha("tree"+id)] = files
	return id
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/repos/acme/specs")
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/user":
		send(map[string]string{"login": "ada"})
	case p == "" && r.Method == "GET":
		send(map[string]string{"default_branch": "main"})
	case strings.HasPrefix(p, "/contents/") && r.Method == "GET":
		name, _ := url.PathUnescape(strings.TrimPrefix(p, "/contents/"))
		ref := r.URL.Query().Get("ref")
		files, ok := f.commits[f.refs[ref]]
		if !ok {
			files = f.commits[ref]
		}
		content, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		send(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	case strings.HasPrefix(p, "/git/ref/heads/"):
		c, ok := f.refs[strings.TrimPrefix(p, "/git/ref/heads/")]
		if !ok {
			w.WriteHeader(404)
			send(map[string]string{"message": "Not Found"})
			return
		}
		send(map[string]any{"object": map[string]string{"sha": c}})
	case strings.HasPrefix(p, "/git/commits/") && r.Method == "GET":
		send(map[string]any{"tree": map[string]string{"sha": sha("tree" + strings.TrimPrefix(p, "/git/commits/"))}})
	case strings.HasPrefix(p, "/git/trees/") && r.Method == "GET":
		var tree []map[string]any
		for path, content := range f.trees[strings.TrimPrefix(p, "/git/trees/")] {
			tree = append(tree, map[string]any{"path": path, "type": "blob", "mode": "100644", "sha": sha(content), "size": len(content)})
		}
		send(map[string]any{"tree": tree})
	case strings.HasPrefix(p, "/git/blobs/") && r.Method == "GET":
		send(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f.blobs[strings.TrimPrefix(p, "/git/blobs/")]))})
	case p == "/git/blobs" && r.Method == "POST":
		var in struct{ Content string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		raw, _ := base64.StdEncoding.DecodeString(in.Content)
		f.blobs[sha(string(raw))] = string(raw)
		send(map[string]string{"sha": sha(string(raw))})
	case p == "/git/trees" && r.Method == "POST":
		var in struct {
			BaseTree string `json:"base_tree"`
			Tree     []struct {
				Path string  `json:"path"`
				SHA  *string `json:"sha"`
			} `json:"tree"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		next := map[string]string{}
		for k, v := range f.trees[in.BaseTree] {
			next[k] = v
		}
		for _, e := range in.Tree {
			if e.SHA == nil {
				delete(next, e.Path)
			} else {
				next[e.Path] = f.blobs[*e.SHA]
			}
		}
		id := sha(fmt.Sprint("newtree", len(f.trees)))
		f.trees[id] = next
		send(map[string]string{"sha": id})
	case p == "/git/commits" && r.Method == "POST":
		var in struct {
			Tree    string   `json:"tree"`
			Parents []string `json:"parents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := sha(fmt.Sprint("newcommit", len(f.commits)))
		if f.parents != nil && len(in.Parents) == 1 {
			f.parents[id] = in.Parents[0]
		}
		f.commits[id] = f.trees[in.Tree]
		f.trees[sha("tree"+id)] = f.trees[in.Tree]
		send(map[string]string{"sha": id})
	case p == "/git/refs" && r.Method == "POST":
		var in struct{ Ref, SHA string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.refs[strings.TrimPrefix(in.Ref, "refs/heads/")] = in.SHA
		w.WriteHeader(201)
		send(map[string]string{})
	case strings.HasPrefix(p, "/git/refs/heads/") && r.Method == "PATCH":
		branch := strings.TrimPrefix(p, "/git/refs/heads/")
		var in struct {
			SHA   string `json:"sha"`
			Force bool   `json:"force"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !in.Force && f.parents[in.SHA] != f.refs[branch] {
			w.WriteHeader(422)
			send(map[string]string{"message": "Update is not a fast forward"})
			return
		}
		f.refs[branch] = in.SHA
		send(map[string]string{})
	case strings.HasPrefix(p, "/pulls/"):
		var n int
		_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/pulls/"), "%d", &n)
		if n < 1 || n > len(f.pulls) {
			http.NotFound(w, r)
			return
		}
		pull := f.pulls[n-1]
		if r.Method == "PATCH" {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			pull["body"] = in["body"]
			send(map[string]string{})
			return
		}
		state := "open"
		if f.closed[n] {
			state = "closed"
		}
		head := pull["head"].(string)
		send(map[string]any{"number": n, "state": state, "html_url": fmt.Sprintf("https://github.com/acme/specs/pull/%d", n),
			"head": map[string]any{"ref": head, "sha": f.refs[head], "repo": map[string]string{"full_name": "acme/specs"}},
			"base": map[string]string{"ref": pull["base"].(string)}})
	case p == "/pulls" && r.Method == "POST":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.pulls = append(f.pulls, in)
		send(map[string]any{"number": len(f.pulls), "html_url": fmt.Sprintf("https://github.com/acme/specs/pull/%d", len(f.pulls))})
	default:
		w.WriteHeader(404)
		send(map[string]string{"message": "Not Found: " + r.Method + " " + r.URL.Path})
	}
}

// REQ-123: a GitHub source reads bundles from a repo, branch, and path; edits are drafts
// until Publish, which opens a pull request and leaves the branch as it was.
func TestGitHubSource_DraftAndPublish(t *testing.T) {
	for _, svc := range services() {
		t.Run(svc.name, func(t *testing.T) {
			ctx := context.Background()
			s := svc.open(t)
			gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
			gh.refs["main"] = gh.commit(map[string]string{
				"docs/pay/SPEC.md":          mainDoc,
				"docs/pay/assets/limits.md": "Limits.\n",
				"src/main.go":               "package main\n",
				"other/x/SPEC.md":           mainDoc,
			})
			srv := httptest.NewServer(gh)
			defer srv.Close()
			s.GitHub = func(context.Context, string) (*github.Client, error) {
				return &github.Client{API: srv.URL, Token: "t"}, nil
			}
			q := s.DB.Queries()
			src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main", Path: "docs",
				CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
			if err := q.InsertGithubSource(ctx, src); err != nil {
				t.Fatal(err)
			}
			if err := s.SyncSource(ctx, src.ID, false); err != nil {
				t.Fatal(err)
			}
			b, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			if err != nil {
				t.Fatalf("the bundle under docs was not read: %v", err)
			}
			if _, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "other/x"}); err == nil {
				t.Error("a bundle outside the source path was read")
			}
			files, _ := version.Files(ctx, q, b.CurrentVersionID.UUID)
			if len(files) != 2 || b.SourceKind != KindGitHub {
				t.Fatalf("files %v, source %s", files, b.SourceKind)
			}
			state, _ := GitHubStateOf(ctx, q, b)
			if state.Draft {
				t.Fatal("a bundle fresh from GitHub is a draft")
			}

			// An edit is a draft; a sync of an unchanged branch keeps it.
			edited := strings.Replace(mainDoc, "Retries.", "Retries, three times.", 1)
			v, _, err := s.Change(ctx, b.ID, b.CurrentVersionID.UUID, source.Op{Kind: source.OpWrite, Path: "SPEC.md", Content: []byte(edited)}, "user-1", "Edit")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SyncSource(ctx, src.ID, true); err != nil {
				t.Fatal(err)
			}
			b, _ = q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			if state, _ = GitHubStateOf(ctx, q, b); !state.Draft || b.CurrentVersionID.UUID != v.ID {
				t.Fatalf("the draft was lost: %+v", state)
			}

			base := gh.refs["main"]
			pr, _, err := s.Publish(ctx, b.ID, "ada@example.com", "Say how many retries", false)
			if err != nil {
				t.Fatal(err)
			}
			if pr.Number != 1 || gh.refs["main"] != base {
				t.Fatalf("pr %+v; main moved: %v", pr, gh.refs["main"] != base)
			}
			head := gh.pulls[0]["head"].(string)
			if got := gh.commits[gh.refs[head]]["docs/pay/SPEC.md"]; got != edited || gh.pulls[0]["base"] != "main" {
				t.Fatalf("the branch %s has %q; pull %+v", head, got, gh.pulls[0])
			}

			// The pull request merges: the next sync ends the draft, with no new version.
			gh.mu.Lock()
			gh.refs["main"] = gh.refs[head]
			gh.mu.Unlock()
			if err := s.SyncSource(ctx, src.ID, false); err != nil {
				t.Fatal(err)
			}
			b, _ = q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			if state, _ = GitHubStateOf(ctx, q, b); state.Draft || state.PR != "" || b.CurrentVersionID.UUID != v.ID {
				t.Fatalf("after the merge: %+v, version changed %v", state, b.CurrentVersionID.UUID != v.ID)
			}

			// A change on GitHub while a draft exists marks it ahead; discard takes GitHub's text.
			if _, _, err := s.Change(ctx, b.ID, v.ID, source.Op{Kind: source.OpWrite, Path: "SPEC.md", Content: []byte(edited + "\nMore.\n")}, "user-1", "Edit"); err != nil {
				t.Fatal(err)
			}
			theirs := strings.Replace(edited, "three", "five", 1)
			gh.mu.Lock()
			gh.refs["main"] = gh.commit(map[string]string{"docs/pay/SPEC.md": theirs, "docs/pay/assets/limits.md": "Limits.\n"})
			gh.mu.Unlock()
			if err := s.SyncSource(ctx, src.ID, false); err != nil {
				t.Fatal(err)
			}
			b, _ = q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			if state, _ = GitHubStateOf(ctx, q, b); !state.Draft || !state.Ahead {
				t.Fatalf("GitHub moved under a draft: %+v", state)
			}
			if _, err := s.DiscardDraft(ctx, b.ID, "user-1"); err != nil {
				t.Fatal(err)
			}
			b, _ = q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			files, _ = version.Files(ctx, q, b.CurrentVersionID.UUID)
			state, _ = GitHubStateOf(ctx, q, b)
			var spec string
			for _, f := range files {
				if f.Path == "SPEC.md" {
					spec = string(f.Content)
				}
			}
			if state.Draft || state.Ahead || spec != theirs {
				t.Fatalf("after discard: %+v, SPEC.md %q", state, spec)
			}
		})
	}
}

// as is ctx with a signed-in member.
func as(ctx context.Context, user string) context.Context {
	return kernel.WithActor(ctx, kernel.Actor{UserID: user, Role: kernel.RoleMember})
}

// asAdmin is ctx with user as an admin, who adds any source URL.
func asAdmin(ctx context.Context, user string) context.Context {
	return kernel.WithActor(ctx, kernel.Actor{UserID: user, Role: kernel.RoleAdmin})
}

// sourceAPI is the bundle API over s, with the built-in profiles.
func sourceAPI(t *testing.T, s *Service) *API {
	t.Helper()
	loaded, err := profile.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	ps := map[string]profile.Versioned{}
	for _, l := range loaded {
		ps[l.Profile.Key] = profile.Versioned{Loaded: l, Version: 1}
	}
	return &API{Service: s, Profiles: func() map[string]profile.Versioned { return ps }}
}

// REQ-128: a source URL that names one doc makes a source for the doc's folder. The profile the
// person picked becomes the doc's adopted type, and the response names the doc to open. A second
// URL in the same folder makes no source: it says "Already added".
func TestGitHubSource_OneDoc(t *testing.T) {
	ctx := asAdmin(context.Background(), "user-1")
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
	gh.refs["main"] = gh.commit(map[string]string{
		"docs/prd-payments.md":               "# Payments\n\n## Requirements\n\n- The system must refund a card payment.\n",
		"docs/prd-payments.assets/limits.md": "Limits.\n",
		"docs/sdd-payments.md":               mainDoc,
		"docs/pay/SPEC.md":                   mainDoc,
	})
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	a := sourceAPI(t, s)
	prd := "prd"
	res, err := a.AddGithubSource(ctx, api.AddGithubSourceRequestObject{Body: &api.AddGithubSourceJSONRequestBody{
		Url: srv.URL + "/acme/specs/blob/main/docs/prd-payments.md", Profile: &prd}})
	if err != nil {
		t.Fatal(err)
	}
	added := res.(api.AddGithubSource200JSONResponse)
	if added.AlreadyAdded || added.Source.Path != "docs" || added.Source.Error != "" {
		t.Fatalf("source = %+v, want a new source for docs with no error", added)
	}
	q := s.DB.Queries()
	d, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/prd-payments"})
	if err != nil {
		t.Fatalf("the doc did not become a spec doc: %v", err)
	}
	if d.ProfileKey != "prd" || added.DocId == nil || *added.DocId != d.ID || added.BundleId == nil || *added.BundleId != d.BundleID {
		t.Errorf("spec doc %+v, response %+v; want the prd doc to open", d, added)
	}
	// The folder is one bundle with both spec docs; its subfolder with its own doc is another.
	docs, _ := q.ListSpecDocsOfBundle(ctx, d.BundleID)
	if len(docs) != 2 {
		t.Errorf("the docs bundle holds %d spec docs, want 2", len(docs))
	}
	if _, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"}); err != nil {
		t.Errorf("docs/pay is not a bundle of the source: %v", err)
	}

	res, err = a.AddGithubSource(ctx, api.AddGithubSourceRequestObject{Body: &api.AddGithubSourceJSONRequestBody{
		Url: srv.URL + "/acme/specs/blob/main/docs/sdd-payments.md"}})
	if err != nil {
		t.Fatal(err)
	}
	again := res.(api.AddGithubSource200JSONResponse)
	if !again.AlreadyAdded || again.Source.Id != added.Source.Id || again.DocId == nil {
		t.Errorf("second URL = %+v, want Already added with the SDD to open", again)
	}
	srcs, _ := q.ListGithubSources(ctx, s.Workspace)
	if len(srcs) != 1 {
		t.Errorf("%d sources, want 1", len(srcs))
	}
}

// REQ-128: a source URL on a branch whose name has a slash names that branch. The URL does not
// say where the branch ends, so the resolver asks the repo, as GitHub does.
func TestResolveGithubUrl_BranchWithASlash(t *testing.T) {
	ctx := asAdmin(context.Background(), "user-1")
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
	files := map[string]string{"docs/prd.md": "# Payments\n\n## Requirements\n\n- The system must refund a card payment.\n"}
	gh.refs["main"] = gh.commit(files)
	gh.refs["feature/retries"] = gh.commit(files)
	gh.refs["release/v1.2"] = gh.commit(files)
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	a := sourceAPI(t, s)
	cases := []struct {
		url, branch, path string
		file              bool
	}{
		{url: "/acme/specs/blob/main/docs/prd.md", branch: "main", path: "docs/prd.md", file: true},
		{url: "/acme/specs/blob/feature/retries/docs/prd.md", branch: "feature/retries", path: "docs/prd.md", file: true},
		{url: "/acme/specs/tree/feature/retries/docs", branch: "feature/retries", path: "docs"},
		{url: "/acme/specs/tree/release/v1.2", branch: "release/v1.2", path: "."},
	}
	for _, c := range cases {
		res, err := a.ResolveGithubUrl(ctx, api.ResolveGithubUrlRequestObject{Body: &api.ResolveGithubUrlJSONRequestBody{Url: srv.URL + c.url}})
		if err != nil {
			t.Errorf("%s: %v", c.url, err)
			continue
		}
		got := res.(api.ResolveGithubUrl200JSONResponse)
		if got.Branch != c.branch || got.Path != c.path || got.File != c.file {
			t.Errorf("%s gave branch %q, path %q, file %v; want %q, %q, %v", c.url, got.Branch, got.Path, got.File, c.branch, c.path, c.file)
		}
	}
}

// TestGitHubSource_AdoptedType pins that a type accepted in Speccy makes a bundle with no
// commit to the repo, and that the repo's own answer replaces it later (REQ-133).
func TestGitHubSource_AdoptedType(t *testing.T) {
	ctx := context.Background()
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
	gh.refs["main"] = gh.commit(map[string]string{
		"docs/prd-payments.md": "# Payments\n\n## Requirements\n\n- The system must refund a card payment.\n",
		"README.md":            "# The repo\n",
	})
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	q := s.DB.Queries()
	src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main",
		Path: "docs", CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
	if err := q.InsertGithubSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	// The scan finds no bundle: the doc names no type and the repo maps nothing.
	if err := s.SyncSource(ctx, src.ID, false); err == nil {
		t.Fatal("a source with no typed doc synced without saying so")
	}
	row, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	_ = json.Unmarshal(row.Skipped, &skipped)
	if len(skipped) != 1 || skipped[0] != "docs/prd-payments.md" {
		t.Fatalf("skipped = %v, want the one doc under the source", skipped)
	}
	head := gh.refs["main"]

	// Accepting the type makes the bundle, and the branch does not move.
	if err := q.SetAdoptedType(ctx, pgdb.SetAdoptedTypeParams{SourceID: src.ID, Path: "docs/prd-payments.md", Profile: "prd"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncSource(ctx, src.ID, true); err != nil {
		t.Fatal(err)
	}
	b, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/prd-payments"})
	if err != nil {
		t.Fatalf("the accepted doc did not become a bundle: %v", err)
	}
	if b.ProfileKey != "prd" {
		t.Errorf("bundle profile = %q, want prd", b.ProfileKey)
	}
	if gh.refs["main"] != head {
		t.Error("the source branch moved: Speccy wrote to the repo")
	}
	// The row stands: the type Speccy holds must not read as the repo's own answer.
	if rows, err := q.ListAdoptedTypes(ctx, src.ID); err != nil || len(rows) != 1 {
		t.Fatalf("adopted types = %+v, %v; want the one the person accepted", rows, err)
	}

	// The repo names the type itself. It wins, the row goes, and the bundle keeps its ID.
	gh.refs["main"] = gh.commit(map[string]string{
		"docs/prd-payments.md": "---\ntype: prd\n---\n\n# Payments\n\n## Requirements\n\n- The system must refund a card payment.\n",
		"README.md":            "# The repo\n",
	})
	if err := s.SyncSource(ctx, src.ID, true); err != nil {
		t.Fatal(err)
	}
	again, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/prd-payments"})
	if err != nil || again.ID != b.ID {
		t.Fatalf("the bundle changed when the repo named the type: %v", err)
	}
	rows, err := q.ListAdoptedTypes(ctx, src.ID)
	if err != nil || len(rows) != 0 {
		t.Errorf("adopted types = %+v, want none once the repo names the type", rows)
	}
}

// TestMappingsFor pins that a folder glob is written only when every doc the scan passed over
// in that folder was accepted. A glob must not take in a doc the person left alone.
func TestMappingsFor(t *testing.T) {
	adopted := []pgdb.AdoptedType{{Path: "notes/audit-trail.md", Profile: "sdd"}}
	// meeting.md was passed over and not accepted, so the mapping names the one doc.
	got := mappingsFor(adopted, []string{"notes/audit-trail.md", "notes/meeting.md"})
	if len(got) != 1 || got[0].Glob != "notes/audit-trail.md" || got[0].Profile != "sdd" {
		t.Fatalf("mappings = %+v, want the one doc", got)
	}
	// With every doc of the folder accepted, one glob covers it.
	adopted = append(adopted, pgdb.AdoptedType{Path: "notes/meeting.md", Profile: "sdd"})
	got = mappingsFor(adopted, []string{"notes/audit-trail.md", "notes/meeting.md"})
	if len(got) != 1 || got[0].Glob != "notes/*.md" {
		t.Fatalf("mappings = %+v, want one folder glob", got)
	}
	// Two types in one folder: one mapping each.
	adopted[1].Profile = "prd"
	got = mappingsFor(adopted, []string{"notes/audit-trail.md", "notes/meeting.md"})
	if len(got) != 2 {
		t.Fatalf("mappings = %+v, want one per doc", got)
	}
}

// TestDismissedDoc pins that a file marked as not a spec leaves the skipped list, and that
// accepting a type for it clears the mark (REQ-133).
func TestDismissedDoc(t *testing.T) {
	ctx := context.Background()
	s := services()[0].open(t)
	q := s.DB.Queries()
	src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main",
		Path: "docs", CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
	if err := q.InsertGithubSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertDismissedDoc(ctx, pgdb.InsertDismissedDocParams{WorkspaceID: s.Workspace,
		SourceID: uuid.NullUUID{UUID: src.ID, Valid: true}, Path: "docs/meeting.md", DismissedBy: "user-1",
		CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	// A second mark of the same file is not an error, and makes no second row.
	if err := q.InsertDismissedDoc(ctx, pgdb.InsertDismissedDocParams{WorkspaceID: s.Workspace,
		SourceID: uuid.NullUUID{UUID: src.ID, Valid: true}, Path: "docs/meeting.md", DismissedBy: "user-1",
		CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListDismissedDocs(ctx, s.Workspace)
	if err != nil || len(rows) != 1 {
		t.Fatalf("dismissed docs = %+v, %v; want one", rows, err)
	}
	// A file of the served folder carries no source, and lives beside it.
	if err := q.InsertDismissedDoc(ctx, pgdb.InsertDismissedDocParams{WorkspaceID: s.Workspace,
		Path: "notes.md", DismissedBy: "user-1", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if rows, err = q.ListDismissedDocs(ctx, s.Workspace); err != nil || len(rows) != 2 {
		t.Fatalf("dismissed docs = %+v, %v; want the source file and the local file", rows, err)
	}
	// Taking the mark off the local file leaves the source's mark alone.
	if err := q.DeleteDismissedDoc(ctx, pgdb.DeleteDismissedDocParams{WorkspaceID: s.Workspace, Path: "notes.md"}); err != nil {
		t.Fatal(err)
	}
	if rows, err = q.ListDismissedDocs(ctx, s.Workspace); err != nil || len(rows) != 1 || rows[0].Path != "docs/meeting.md" {
		t.Fatalf("dismissed docs = %+v, %v; want the source file only", rows, err)
	}
}

// #67: a source that is deleted and added again brings its bundles back, with their history,
// and a source for a parent folder takes over the one it covers.
func TestGitHubSource_AddedAgainTakesOver(t *testing.T) {
	ctx := asAdmin(context.Background(), "user-1")
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
	gh.refs["main"] = gh.commit(map[string]string{"docs/pay/SPEC.md": mainDoc})
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	a := sourceAPI(t, s)
	q := s.DB.Queries()
	add := func(u string) api.AddedSource {
		t.Helper()
		res, err := a.AddGithubSource(ctx, api.AddGithubSourceRequestObject{Body: &api.AddGithubSourceJSONRequestBody{Url: srv.URL + u}})
		if err != nil {
			t.Fatal(err)
		}
		out := api.AddedSource(res.(api.AddGithubSource200JSONResponse))
		if out.Source.Error != "" {
			t.Fatalf("add %s: %s", u, out.Source.Error)
		}
		return out
	}
	first := add("/acme/specs/tree/main/docs/pay")
	d := head(t, s, "docs/pay")
	if _, err := a.DeleteGithubSource(ctx, api.DeleteGithubSourceRequestObject{SourceId: first.Source.Id}); err != nil {
		t.Fatal(err)
	}
	again := add("/acme/specs/tree/main/docs/pay")
	back := head(t, s, "docs/pay")
	if back.ID != d.ID || back.ArchivedAt.Valid || again.BundleId == nil || *again.BundleId != d.BundleID {
		t.Errorf("after the source came back: doc %+v, response %+v; want the same live doc", back, again)
	}

	parent := add("/acme/specs/tree/main/docs")
	if parent.AlreadyAdded {
		t.Fatal("a parent folder is not already added")
	}
	srcs, _ := q.ListGithubSources(ctx, s.Workspace)
	if len(srcs) != 1 || srcs[0].ID != parent.Source.Id {
		t.Errorf("sources = %+v, want only the parent", srcs)
	}
	if moved := head(t, s, "docs/pay"); moved.ID != d.ID || moved.ArchivedAt.Valid {
		t.Errorf("the parent did not take over docs/pay: %+v", moved)
	}
}

// #68: a sync with no GitHub credential keeps its error on the source, so the app shows it. It
// used to reach the server log only.
func TestGitHubSource_NoCredentialKeepsTheError(t *testing.T) {
	ctx := context.Background()
	s := services()[0].open(t)
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return nil, kernel.Invalid("gh_logged_out", "The gh login does not cover github.com.")
	}
	q := s.DB.Queries()
	src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main",
		Path: "docs", CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
	if err := q.InsertGithubSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncSource(ctx, src.ID, false); err == nil {
		t.Fatal("a sync with no credential succeeded")
	}
	row, err := q.GetGithubSource(ctx, pgdb.GetGithubSourceParams{WorkspaceID: s.Workspace, ID: src.ID})
	if err != nil || !strings.Contains(row.Error, "gh login") {
		t.Errorf("source error = %q, %v; want the credential error", row.Error, err)
	}
}

// A spec doc of a GitHub source reads the .speccy.yaml of its source's repo, as the last sync
// read it: its link patterns reach the review in hosted mode, where no folder is served.
func TestGitHubSource_RepoConfigOfSpecDoc(t *testing.T) {
	for _, svc := range services() {
		t.Run(svc.name, func(t *testing.T) {
			ctx := context.Background()
			s := svc.open(t)
			gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
			gh.refs["main"] = gh.commit(map[string]string{
				".speccy.yaml":     "link_patterns:\n  jira: https://acme.atlassian.net/browse/{key}\nadoption:\n  relaxed: [lint.placeholder]\n",
				"docs/pay/SPEC.md": mainDoc,
			})
			srv := httptest.NewServer(gh)
			defer srv.Close()
			s.GitHub = func(context.Context, string) (*github.Client, error) {
				return &github.Client{API: srv.URL, Token: "t"}, nil
			}
			q := s.DB.Queries()
			src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main", Path: "docs",
				CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
			if err := q.InsertGithubSource(ctx, src); err != nil {
				t.Fatal(err)
			}
			if err := s.SyncSource(ctx, src.ID, false); err != nil {
				t.Fatal(err)
			}
			b, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := s.RepoConfig(ctx, b)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LinkPatterns["jira"] == "" || len(cfg.Adoption.Relaxed) != 1 {
				t.Errorf("repo config of the GitHub spec doc = %+v, want the repo's link pattern and adoption", cfg)
			}
		})
	}
}

// docs/specs/carry-repo-files.md: a GitHub source on one folder carries the repo files its doc
// links above that folder, read from the repo at the same commit, and refuses a file that the
// repo's .gitignore names.
func TestGitHubSource_CarriesRepoFiles(t *testing.T) {
	ctx := asAdmin(context.Background(), "user-1")
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{}}
	gh.refs["main"] = gh.commit(map[string]string{
		".gitignore":            "config/prod-*.yaml\n",
		"docs/pay/SPEC.md":      mainDoc + "\nSee the [bus](../../shared/bus.md) and the [keys](../../config/prod-keys.yaml).\n",
		"shared/bus.md":         "# Bus\n\nThe bus keeps each event for 7 days.\n",
		"config/prod-keys.yaml": "key: tracked by mistake\n",
	})
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	if _, err := sourceAPI(t, s).AddGithubSource(ctx, api.AddGithubSourceRequestObject{Body: &api.AddGithubSourceJSONRequestBody{
		Url: srv.URL + "/acme/specs/tree/main/docs/pay"}}); err != nil {
		t.Fatal(err)
	}
	q := s.DB.Queries()
	d, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
	if err != nil {
		t.Fatal(err)
	}
	files, err := version.Files(ctx, q, d.CurrentVersionID.UUID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path+"<"+f.CarriedBy)
	}
	if want := "@repo/shared/bus.md<SPEC.md SPEC.md<"; strings.Join(got, " ") != want {
		t.Errorf("files %q, want %q", strings.Join(got, " "), want)
	}
	v, _ := q.GetVersion(ctx, pgdb.GetVersionParams{SpecDocID: d.ID, ID: d.CurrentVersionID.UUID})
	if !strings.Contains(string(v.Refs), `"../../config/prod-keys.yaml","state":"ignored"`) {
		t.Errorf("refs %s, want the keys file refused as ignored", v.Refs)
	}
}

// #189: Publish adds a commit to the doc's open Speccy pull request. Commits someone else put on
// its branch merge into the draft first; lines changed both ways stop the publish; a closed
// pull request gets a new one.
func TestGitHubSource_PublishUpdatesPullRequest(t *testing.T) {
	ctx := context.Background()
	s := services()[0].open(t)
	gh := &fakeGitHub{refs: map[string]string{}, commits: map[string]map[string]string{}, blobs: map[string]string{}, trees: map[string]map[string]string{},
		parents: map[string]string{}, closed: map[int]bool{}}
	gh.refs["main"] = gh.commit(map[string]string{"docs/pay/SPEC.md": mainDoc, "docs/pay/assets/limits.md": "Limits.\n"})
	srv := httptest.NewServer(gh)
	defer srv.Close()
	s.GitHub = func(context.Context, string) (*github.Client, error) {
		return &github.Client{API: srv.URL, Token: "t"}, nil
	}
	q := s.DB.Queries()
	src := pgdb.InsertGithubSourceParams{ID: kernel.NewID(), WorkspaceID: s.Workspace, Repo: "acme/specs", Branch: "main", Path: "docs",
		CreatedBy: "user-1", CreatedAt: time.Now().UTC()}
	if err := q.InsertGithubSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncSource(ctx, src.ID, false); err != nil {
		t.Fatal(err)
	}
	doc := func() pgdb.SpecDoc {
		b, err := q.GetSpecDocBySlug(ctx, pgdb.GetSpecDocBySlugParams{WorkspaceID: s.Workspace, Slug: "docs/pay"})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	text := mainDoc
	edit := func(old, new string) {
		t.Helper()
		b := doc()
		if !strings.Contains(text, old) {
			t.Fatalf("the doc has no %q", old)
		}
		text = strings.Replace(text, old, new, 1)
		if _, _, err := s.Change(ctx, b.ID, b.CurrentVersionID.UUID, source.Op{Kind: source.OpWrite, Path: "SPEC.md", Content: []byte(text)}, "user-1", "Edit"); err != nil {
			t.Fatal(err)
		}
	}
	onBranch := func(pr int) string {
		gh.mu.Lock()
		defer gh.mu.Unlock()
		return gh.commits[gh.refs[gh.pulls[pr-1]["head"].(string)]]["docs/pay/SPEC.md"]
	}
	// A reviewer commits on the branch, as an accepted suggestion does.
	suggest := func(pr int, old, new string) {
		gh.mu.Lock()
		defer gh.mu.Unlock()
		head := gh.pulls[pr-1]["head"].(string)
		files := map[string]string{}
		for k, v := range gh.commits[gh.refs[head]] {
			files[k] = v
		}
		files["docs/pay/SPEC.md"] = strings.Replace(files["docs/pay/SPEC.md"], old, new, 1)
		id := gh.commit(files)
		gh.parents[id] = gh.refs[head]
		gh.refs[head] = id
	}

	edit("Retries.", "Retries, three times.")
	pr, updated, err := s.Publish(ctx, doc().ID, "ada@example.com", "", false)
	if err != nil || updated || pr.Number != 1 {
		t.Fatalf("first publish: pr %d, updated %v, err %v", pr.Number, updated, err)
	}

	// A second edit goes to the same pull request.
	edit("# Payments", "# Payment service")
	pr, updated, err = s.Publish(ctx, doc().ID, "ada@example.com", "", false)
	if err != nil || !updated || pr.Number != 1 || len(gh.pulls) != 1 || onBranch(1) != text {
		t.Fatalf("update: pr %d, updated %v, err %v, pulls %d, branch %q", pr.Number, updated, err, len(gh.pulls), onBranch(1))
	}
	if _, _, err := s.Publish(ctx, doc().ID, "ada@example.com", "", false); !hasCode(err, "no_new_changes") {
		t.Fatalf("publish with no edit: %v", err)
	}

	// A suggestion on another line merges into the draft, and the update holds both.
	suggest(1, "three times", "three times, with backoff")
	edit("# Payment service", "# Payment gateway")
	if _, updated, err = s.Publish(ctx, doc().ID, "ada@example.com", "", false); err != nil || !updated {
		t.Fatalf("update after a suggestion: %v", err)
	}
	want := strings.Replace(text, "three times", "three times, with backoff", 1)
	if got := onBranch(1); got != want {
		t.Fatalf("the branch has\n%s\nwant\n%s", got, want)
	}
	files, _ := version.Files(ctx, q, doc().CurrentVersionID.UUID)
	for _, f := range files {
		if f.Path == "SPEC.md" && string(f.Content) != want {
			t.Fatalf("the draft lacks the suggestion:\n%s", f.Content)
		}
	}
	text = want

	// The same line changed both ways stops the publish and pushes nothing.
	suggest(1, "# Payment gateway", "# Card payments")
	edit("# Payment gateway", "# Payments API")
	before := onBranch(1)
	if _, _, err := s.Publish(ctx, doc().ID, "ada@example.com", "", false); !hasCode(err, "pr_conflict") || !strings.Contains(err.Error(), "SPEC.md line") {
		t.Fatalf("conflict: %v", err)
	}
	if onBranch(1) != before {
		t.Fatal("a conflict pushed a commit")
	}

	// A new pull request on request, and after the last one closed.
	if pr, updated, err = s.Publish(ctx, doc().ID, "ada@example.com", "", true); err != nil || updated || pr.Number != 2 {
		t.Fatalf("new pull request: pr %d, updated %v, err %v", pr.Number, updated, err)
	}
	gh.mu.Lock()
	gh.closed[2] = true
	gh.mu.Unlock()
	edit("# Payments API", "# Payments API v2")
	if pr, updated, err = s.Publish(ctx, doc().ID, "ada@example.com", "", false); err != nil || updated || pr.Number != 3 {
		t.Fatalf("after a close: pr %d, updated %v, err %v", pr.Number, updated, err)
	}
}

func hasCode(err error, code string) bool {
	ke, ok := kernel.AsError(err)
	return ok && ke.Code == code
}
