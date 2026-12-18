package http

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	nethttp "net/http"
	"strings"

	"github.com/google/uuid"

	pgdb "github.com/alternayte/speccy/db/postgres"
	"github.com/alternayte/speccy/internal/features/share"
	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
	"github.com/alternayte/speccy/internal/store"
)

// access is who may call an operation (SDD §3, §14.2).
type access int

const (
	public      access = iota + 1 // anyone, signed in or not
	reader                        // a member, or a guest on any share link
	member                        // a signed-in member
	bundleRead                    // a member or guest who can see the path's bundle (REQ-084)
	bundleAI                      // like bundleRead, but never a guest: guests do not ask the AI, waive, or approve (REQ-086)
	bundleEdit                    // an author of the path's bundle, or an admin
	adminOnly                     // an admin (SDD §3: the only role that sees model configuration)
	profileEdit                   // a maintainer of the path's profile, or an admin
	maintainer                    // a maintainer of any profile, or an admin (REQ-092)
)

// operations is the role table: one row for every operation in api/openapi.yaml. An
// operation with no row is refused. T-041 checks that the table is complete and enforced.
var operations = map[string]access{
	"getMeta": public,
	"getMe":   public,
	// Share links (REQ-085, REQ-086): the token is the credential.
	"getShare":  public,
	"joinShare": public,
	// First-run setup: the setup token is the credential, and it ends when an admin exists.
	"getSetup":   public,
	"startSetup": public,

	"renderMarkdown": reader,

	"listBundles":   member,
	"createBundle":  member,
	"importBundle":  member,
	"previewImport": member,
	"listProfiles":  member,
	// The files the local scan passed over, and the type that makes one a bundle (REQ-001).
	"listSkipped":  member,
	"adoptSkipped": member,
	"guessProfile": member,
	"suggestLinks": member,
	// A content review calls the models; guests do not ask the AI (REQ-086).
	"reviewContent": member,
	// A review of a GitHub URL reads the repo with the workspace credential, as a verification
	// run does, and calls the models.
	"reviewUrl": member,
	// The state and the result of a queued review from POST /reviews or POST /reviews/url. Its
	// result has doc text of no bundle, as the report has: members read it.
	"getReviewRequest": member,
	// Pull request batches run in local mode only. Questions to authors and pending reviews post
	// as the caller: the gh login in local mode, the caller's GitHub user token in hosted mode
	// (docs/specs/pr-review-batch.md, docs/specs/pr-source-and-github-review.md). A GitHub review
	// checks that the caller can see each spec doc it holds.
	"planGithubReview": member,
	"postGithubReview": member,
	"createPrBatch":    member,
	"getPrBatch":       member,
	"startPrBatch":     member,
	"cancelPrBatch":    member,
	"askAuthor":        member,
	"listPending":      member,
	"deletePending":    member,
	"discardPending":   member,
	"recordPending":    member,
	// The conflicts of a profile's checks: one model call, and no doc text.
	"findCheckConflicts": member,
	// Its report has doc text of no bundle, so no bundle visibility applies: members read it.
	"getContentReviewReport": member,
	// The channel webhook is a secret and a workspace setting.
	"getNotifications":    adminOnly,
	"setNotifications":    adminOnly,
	"deleteNotifications": adminOnly,
	"testNotifications":   adminOnly,

	"getBundle":       bundleRead,
	"getSpecDoc":      bundleRead,
	"listFiles":       bundleRead,
	"getFileContent":  bundleRead,
	"listVersions":    bundleRead,
	"diffVersions":    bundleRead,
	"exportBundle":    bundleRead,
	"listRuns":        bundleRead,
	"listAssumptions": bundleRead,
	"getTrace":        bundleRead,
	"getRun":          bundleRead,
	"runEvents":       bundleRead,
	"listFindings":    bundleRead,
	"listClaims":      bundleRead,
	"listQuestions":   bundleRead,
	"getBundleAccess": bundleRead,
	"getQuestions":    bundleRead,
	"getRunReport":    bundleRead,

	"startRun":    bundleAI,
	"estimateRun": bundleAI,
	// REQ-007: the diff summary asks the AI.
	"summarizeDiff": bundleAI,

	// Threads (REQ-087): a guest reads and writes threads for humans on the shared bundle;
	// the thread rules refuse the rest. A thread's bundle comes from its path.
	"listBundleThreads": bundleRead,
	"openBundleThread":  bundleRead,
	"getThread":         bundleRead,
	"postMessage":       bundleRead,
	"markDecision":      bundleAI,
	"setThreadBlocking": bundleAI,
	"setThreadStatus":   bundleAI,

	// Waivers and approvals (REQ-072 to REQ-076): members who can see the bundle; the waiver
	// policy and the approval rules decide the rest.
	"listWaivers":     bundleRead,
	"requestWaiver":   bundleAI,
	"approveWaiver":   bundleAI,
	"rejectWaiver":    bundleAI,
	"getBundleStatus": bundleRead,
	"approveBundle":   bundleAI,
	"requestReview":   bundleEdit,

	// A withdrawal takes an Acknowledgement out of the sidecar with no approval, so only a
	// person who can edit the doc may do it.
	"withdrawAcknowledgement": bundleEdit,
	// A fresh set of build questions changes what the next review asks, as an edit does.
	"freshQuestions": bundleEdit,

	"listPeople":        member,
	"getInbox":          member,
	"markInboxSeen":     member,
	"markInboxItemRead": member,
	"getInsights":       maintainer,

	"getProfile":         member,
	"listProfileThreads": member,
	"openProfileThread":  member,
	"updateProfile":      profileEdit,
	"createProfile":      adminOnly,
	"deleteProfile":      adminOnly,
	// A rollback is an edit of the profile, so it takes the same gate.
	"rollbackProfile":     profileEdit,
	"diffProfileVersions": member,
	"setMaintainers":      adminOnly,

	"adoptFrontmatter": bundleEdit,
	"setBundleProfile": bundleEdit,
	// A handoff reads the bundle and records who took it (REQ-136).
	"listHandoffs": bundleRead,
	// A breakdown is read by anyone who reads the bundle. Only a person who can edit the doc
	// proposes, edits, checks or pushes it; a reviewer comments through a thread (#156).
	"getBreakdown":           bundleRead,
	"exportBreakdown":        bundleRead,
	"proposeBreakdown":       bundleEdit,
	"getBreakdownProposal":   bundleRead,
	"editBreakdown":          bundleEdit,
	"updateBreakdown":        bundleEdit,
	"checkBreakdownReaders":  bundleEdit,
	"listBreakdownTargets":   bundleEdit,
	"listBreakdownAssignees": bundleEdit,
	"listBreakdownLabels":    bundleEdit,
	"suggestBreakdownLabels": bundleEdit,
	"listBreakdownProjects":  bundleEdit,
	"getBreakdownPlan":       bundleEdit,
	"readBreakdownTracker":   bundleRead,
	"takeWorkItem":           bundleAI,
	"pushBreakdown":          bundleEdit,
	// A work item names no bundle in its path, so the path gives no bundle to scope on.
	"getWorkItem":    member,
	"takeHandoff":    bundleAI,
	"takeHandoffZip": bundleAI,
	// A verification run reads the bundle and the code, and opens a blocking thread when a
	// MUST outcome blocks. It changes no verdict itself.
	"listVerifications": bundleRead,
	// An author of the bundle or an admin deletes it; the handler checks which.
	"deleteBundlePlan": bundleRead,
	"deleteBundle":     bundleEdit,
	"runVerification":  bundleAI,
	// Resolving a target reads GitHub with the workspace credential, so a guest may not.
	"resolveVerificationTarget": bundleAI,
	"verificationDefaults":      bundleRead,
	// A verification waiver follows the waiver policy, exactly as a check waiver does.
	"requestVerificationWaiver": bundleAI,
	// A run names no bundle in its path, so the path gives no bundle to scope on.
	"getVerification":    member,
	"verificationEvents": member,
	// A build report names a handoff, not a bundle, so the path gives no bundle to scope on.
	// A workspace member may report; a guest may not (REQ-137).
	"reportBuild":    member,
	"putFileContent": bundleEdit,
	"deleteFile":     bundleEdit,
	"renameFile":     bundleEdit,
	"addTraceIds":    bundleEdit,
	"coverTraceId":   bundleEdit,
	"removeLink":     bundleEdit,
	// REQ-025: the author asks for a fix and accepts it.
	"suggestFix": bundleEdit,
	"acceptFix":  bundleEdit,
	// The bulk fix of a reword check is the same two steps for a whole check.
	"suggestFixes":   bundleEdit,
	"acceptFixes":    bundleEdit,
	"suggestAnswers": bundleEdit,
	// The prompt names the doc and holds no doc text.
	"getFixPrompt": bundleRead,
	// REQ-123: authors publish and discard drafts of GitHub bundles.
	"publishBundle":   bundleEdit,
	"discardDraft":    bundleEdit,
	"setVisibility":   bundleEdit,
	"createShareLink": bundleEdit,
	"revokeShareLink": bundleEdit,

	"listLinearSites":     adminOnly,
	"createLinearSite":    adminOnly,
	"updateLinearSite":    adminOnly,
	"deleteLinearSite":    adminOnly,
	"listLinearSiteTeams": adminOnly,
	"listBackends":        adminOnly,
	"createBackend":       adminOnly,
	"updateBackend":       adminOnly,
	"deleteBackend":       adminOnly,
	"testBackend":         adminOnly,
	"listBackendModels":   adminOnly,
	"listPresets":         adminOnly,
	"listRoles":           adminOnly,
	"assignRole":          adminOnly,
	"unassignRole":        adminOnly,
	"getBudget":           adminOnly,
	"setBudget":           adminOnly,
	"listMCPConnections":  adminOnly,
	"createMCPConnection": adminOnly,
	"updateMCPConnection": adminOnly,
	"deleteMCPConnection": adminOnly,
	// docs/specs/url-connectors.md: a URL connector holds a sealed header, like an MCP secret.
	"listURLConnectors":  adminOnly,
	"createURLConnector": adminOnly,
	"updateURLConnector": adminOnly,
	"deleteURLConnector": adminOnly,
	"listMCPTools":       adminOnly,
	"listInvites":        adminOnly,
	"createInvite":       adminOnly,
	"revokeInvite":       adminOnly,
	"createResetLink":    adminOnly,
	"getSettings":        adminOnly,
	// DEC-019: the GitHub token and its sources are workspace setup.
	"getGithubConnection":    adminOnly,
	"setGithubConnection":    adminOnly,
	"deleteGithubConnection": adminOnly,
	"startGithubApp":         adminOnly,
	"deleteGithubApp":        adminOnly,
	"listGithubSources":      member,
	// docs/specs/self-serve-pull-request-source.md: a member adds a pull request they opened
	// or review; the handler checks it, and keeps every other source URL for an admin.
	"resolveGithubUrl":   member,
	"addGithubSource":    member,
	"deleteGithubSource": adminOnly,
	"syncGithubSource":   adminOnly,
	// REQ-133: adopting a source's docs and writing the repo's mapping change what the
	// workspace reviews, so they are an admin's call. The list itself is not.
	"listSkippedDocs":      member,
	"listDismissedDocs":    member,
	"dismissDoc":           member,
	"undismissDoc":         member,
	"adoptSkippedDocs":     adminOnly,
	"publishSourceMapping": adminOnly,
	"setSettings":          adminOnly,
}

// Authz enforces the role table for one workspace.
type Authz struct {
	DB        *store.DB
	Workspace uuid.UUID
}

var (
	errSignIn    = kernel.Unauthorized("sign_in_required", "Sign in to use Speccy.")
	errForbidden = kernel.Forbidden("forbidden", "Your role does not allow this.")
	errGuest     = kernel.Forbidden("guest_not_allowed", "A guest can read this bundle only. Sign in to do this.")
	errNoBundle  = kernel.NotFound("bundle_not_found", "No bundle has this ID, or you cannot see it.")
)

// Middleware is the strict-server middleware that checks each operation.
func (z *Authz) Middleware(f api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
	return func(ctx context.Context, w nethttp.ResponseWriter, r *nethttp.Request, req any) (any, error) {
		if err := z.check(ctx, r, operationID); err != nil {
			return nil, err
		}
		return f(ctx, w, r, req)
	}
}

func (z *Authz) check(ctx context.Context, r *nethttp.Request, op string) error {
	// oapi-codegen passes the Go name (GetBundle); the table uses the operationId (getBundle).
	if op != "" {
		op = strings.ToLower(op[:1]) + op[1:]
	}
	need, ok := operations[op]
	if !ok {
		slog.ErrorContext(ctx, "an operation has no row in the role table", "operation", op)
		return errForbidden
	}
	a := kernel.ActorFrom(ctx)
	switch need {
	case public:
		return nil
	case reader:
		if a.Anonymous() {
			return errSignIn
		}
		return nil
	case member:
		return z.memberOnly(a)
	case profileEdit, maintainer:
		if err := z.memberOnly(a); err != nil {
			return err
		}
		if a.IsAdmin() {
			return nil
		}
		q := z.DB.Queries()
		var ok bool
		var err error
		if need == profileEdit {
			ok, err = q.IsProfileMaintainer(ctx, pgdb.IsProfileMaintainerParams{WorkspaceID: z.Workspace, Key: r.PathValue("key"), UserID: a.UserID})
		} else {
			ok, err = q.IsAnyMaintainer(ctx, pgdb.IsAnyMaintainerParams{WorkspaceID: z.Workspace, UserID: a.UserID})
		}
		if err != nil {
			return err
		}
		if !ok {
			return kernel.Forbidden("not_maintainer", "Only a maintainer of this profile or an admin can do this.")
		}
		return nil
	case adminOnly:
		if err := z.memberOnly(a); err != nil {
			return err
		}
		if !a.IsAdmin() {
			return errForbidden
		}
		return nil
	}

	if a.Anonymous() {
		return errSignIn
	}
	if need != bundleRead && a.Guest != nil {
		return errGuest
	}
	b, err := z.pathBundle(ctx, r)
	if errors.Is(err, errProfileThread) {
		// A suggestion thread on a profile (REQ-015): members only.
		return z.memberOnly(a)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errNoBundle
	}
	if err != nil {
		return err
	}
	if b.ArchivedAt.Valid {
		return errNoBundle
	}
	q := z.DB.Queries()
	canRead, err := share.CanReadBundle(ctx, q, a, b)
	if err != nil {
		return err
	}
	if !canRead {
		return errNoBundle // do not show that a hidden bundle exists
	}
	if need == bundleEdit {
		canEdit, err := share.CanEditBundle(ctx, q, a, b.ID)
		if err != nil {
			return err
		}
		if !canEdit {
			return kernel.Forbidden("not_author", "Only an author of this bundle or an admin can change it.")
		}
		// The doc of a pull request that closed, or that another bundle now holds, is read-only
		// (docs/specs/pr-source-and-github-review.md).
		if s := r.PathValue("docId"); s != "" {
			if id, err := uuid.Parse(s); err == nil {
				if d, err := q.GetSpecDoc(ctx, pgdb.GetSpecDocParams{WorkspaceID: z.Workspace, ID: id}); err == nil {
					if why := share.ReadOnly(d); why != "" {
						return kernel.Forbidden("read_only", "%s", why)
					}
				}
			}
		}
	}
	return nil
}

func (z *Authz) memberOnly(a kernel.Actor) error {
	if a.Guest != nil {
		return errGuest
	}
	if a.UserID == "" {
		return errSignIn
	}
	return nil
}

// pathBundle returns the bundle that the request's path names: directly, or through a spec
// doc, a run, a thread or a waiver. Visibility and authors belong to the bundle.
func (z *Authz) pathBundle(ctx context.Context, r *nethttp.Request) (pgdb.Bundle, error) {
	q := z.DB.Queries()
	if s := r.PathValue("bundleId"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return pgdb.Bundle{}, sql.ErrNoRows
		}
		return q.GetBundle(ctx, pgdb.GetBundleParams{WorkspaceID: z.Workspace, ID: id})
	}
	doc, err := z.pathDoc(ctx, r)
	if err != nil {
		return pgdb.Bundle{}, err
	}
	return q.GetBundle(ctx, pgdb.GetBundleParams{WorkspaceID: z.Workspace, ID: doc})
}

// pathDoc returns the bundle ID of the spec doc that the request's path names, directly or
// through a run, a thread or a waiver.
func (z *Authz) pathDoc(ctx context.Context, r *nethttp.Request) (uuid.UUID, error) {
	q := z.DB.Queries()
	of := func(id uuid.UUID) (uuid.UUID, error) {
		d, err := q.GetSpecDoc(ctx, pgdb.GetSpecDocParams{WorkspaceID: z.Workspace, ID: id})
		return d.BundleID, err
	}
	if s := r.PathValue("docId"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, sql.ErrNoRows
		}
		return of(id)
	}
	if s := r.PathValue("runId"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, sql.ErrNoRows
		}
		run, err := q.GetRun(ctx, pgdb.GetRunParams{WorkspaceID: z.Workspace, ID: id})
		if err != nil {
			return uuid.Nil, err
		}
		return of(run.SpecDocID)
	}
	if s := r.PathValue("threadId"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, sql.ErrNoRows
		}
		t, err := q.GetThreadView(ctx, pgdb.GetThreadViewParams{WorkspaceID: z.Workspace, ID: id})
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, kernel.NotFound("thread_not_found", "No thread has this ID.")
		}
		if err != nil {
			return uuid.Nil, err
		}
		if !t.SpecDocID.Valid {
			return uuid.Nil, errProfileThread
		}
		return of(t.SpecDocID.UUID)
	}
	if s := r.PathValue("waiverId"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, sql.ErrNoRows
		}
		w, err := q.GetWaiverView(ctx, pgdb.GetWaiverViewParams{WorkspaceID: z.Workspace, ID: id})
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, kernel.NotFound("waiver_not_found", "No waiver has this ID.")
		}
		if err != nil {
			return uuid.Nil, err
		}
		return of(w.SpecDocID)
	}
	return uuid.Nil, errors.New("the operation names no bundle or spec doc in its path")
}

// errProfileThread marks a thread that belongs to a profile, not a bundle.
var errProfileThread = errors.New("the thread belongs to a profile")
