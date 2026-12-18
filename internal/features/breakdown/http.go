package breakdown

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/alternayte/speccy/internal/http/api"
	"github.com/alternayte/speccy/internal/kernel"
)

// GetBreakdown returns the breakdown of a doc.
func (a *API) GetBreakdown(ctx context.Context, req api.GetBreakdownRequestObject) (api.GetBreakdownResponseObject, error) {
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	return api.GetBreakdown200JSONResponse(a.ToAPI(ctx, v)), nil
}

// ProposeBreakdown queues a proposal of a new breakdown of the doc's current version.
func (a *API) ProposeBreakdown(ctx context.Context, req api.ProposeBreakdownRequestObject) (api.ProposeBreakdownResponseObject, error) {
	ack := req.Body != nil && req.Body.Acknowledged != nil && *req.Body.Acknowledged
	tracker, site := "", (*uuid.UUID)(nil)
	if req.Body != nil {
		if req.Body.Tracker != nil {
			tracker = string(*req.Body.Tracker)
		}
		site = req.Body.SiteId
	}
	out, err := a.QueueProposal(ctx, req.DocId, ack, tracker, site)
	if err != nil {
		return nil, err
	}
	return api.ProposeBreakdown202JSONResponse(out), nil
}

// EditBreakdown applies edits.
func (a *API) EditBreakdown(ctx context.Context, req api.EditBreakdownRequestObject) (api.EditBreakdownResponseObject, error) {
	ops, err := opsOf(req.Body.Ops)
	if err != nil {
		return nil, err
	}
	if req.Body.BasedOn <= 0 {
		return nil, kernel.Invalid("no_based_on", "Pass based_on: the revision of the breakdown you read.")
	}
	if _, err := a.Edit(ctx, req.DocId, req.Body.BasedOn, ops); err != nil {
		return nil, err
	}
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	return api.EditBreakdown200JSONResponse(a.ToAPI(ctx, v)), nil
}

// opsOf reads the API ops. The field names of an op are the same in the API and in Op.
func opsOf(in []api.BreakdownOp) ([]Op, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out []Op
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&out); err != nil {
		return nil, kernel.Invalid("bad_op", "The changes do not read: %s.", err.Error())
	}
	return out, nil
}

// UpdateBreakdown moves a stale breakdown to the doc's current version.
func (a *API) UpdateBreakdown(ctx context.Context, req api.UpdateBreakdownRequestObject) (api.UpdateBreakdownResponseObject, error) {
	ack := req.Body.Acknowledged != nil && *req.Body.Acknowledged
	if _, err := a.UpdateToVersion(ctx, req.DocId, req.Body.BasedOn, ack); err != nil {
		return nil, err
	}
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	return api.UpdateBreakdown200JSONResponse(a.ToAPI(ctx, v)), nil
}

// CheckBreakdownReaders runs the reader check on one item.
func (a *API) CheckBreakdownReaders(ctx context.Context, req api.CheckBreakdownReadersRequestObject) (api.CheckBreakdownReadersResponseObject, error) {
	if _, err := a.CheckReaders(ctx, req.DocId, req.Body.Item, 0); err != nil {
		return nil, err
	}
	v, err := a.view(ctx, a.DB.Queries(), req.DocId)
	if err != nil {
		return nil, err
	}
	return api.CheckBreakdownReaders200JSONResponse(a.ToAPI(ctx, v)), nil
}

// PushBreakdown applies the change summary.
func (a *API) PushBreakdown(ctx context.Context, req api.PushBreakdownRequestObject) (api.PushBreakdownResponseObject, error) {
	ack := req.Body.Acknowledged != nil && *req.Body.Acknowledged
	res, err := a.Push(ctx, req.DocId, req.Body.BasedOn, deref(req.Body.Cancel), ack)
	if err != nil {
		return nil, err
	}
	out := api.PushBreakdown200JSONResponse{HandoffId: res.Handoff, Created: []api.CreatedIssue{}, Done: nonNil(res.Done),
		Breakdown: a.ToAPI(ctx, res.View)}
	for _, c := range res.Created {
		out.Created = append(out.Created, api.CreatedIssue{Kind: api.CreatedIssueKind(c.Kind), Id: c.ID, Title: c.Title, Key: c.Key, Url: c.URL})
	}
	return out, nil
}

// TakeWorkItem takes one ready item for the caller.
func (a *API) TakeWorkItem(ctx context.Context, req api.TakeWorkItemRequestObject) (api.TakeWorkItemResponseObject, error) {
	out, err := a.Take(ctx, req.DocId)
	if err != nil {
		return nil, err
	}
	return api.TakeWorkItem200JSONResponse(out), nil
}

// SuggestBreakdownLabels queues a job that suggests the labels again.
func (a *API) SuggestBreakdownLabels(ctx context.Context, req api.SuggestBreakdownLabelsRequestObject) (api.SuggestBreakdownLabelsResponseObject, error) {
	out, err := a.QueueLabels(ctx, req.DocId)
	if err != nil {
		return nil, err
	}
	return api.SuggestBreakdownLabels202JSONResponse(out), nil
}

// ExportBreakdown writes the breakdown as markdown or CSV.
func (a *API) ExportBreakdown(ctx context.Context, req api.ExportBreakdownRequestObject) (api.ExportBreakdownResponseObject, error) {
	raw, err := a.Export(ctx, req.DocId, req.Params.Format)
	if err != nil {
		return nil, err
	}
	if req.Params.Format == "csv" || req.Params.Format == "jira" {
		return api.ExportBreakdown200TextcsvResponse{Body: bytes.NewReader(raw), ContentLength: int64(len(raw))}, nil
	}
	return api.ExportBreakdown200TextmarkdownResponse{Body: bytes.NewReader(raw), ContentLength: int64(len(raw))}, nil
}

// GetWorkItem returns the slice of the spec one work item builds.
func (a *API) GetWorkItem(ctx context.Context, req api.GetWorkItemRequestObject) (api.GetWorkItemResponseObject, error) {
	out, err := a.WorkItem(ctx, req.Params.Ref)
	if err != nil {
		return nil, err
	}
	return api.GetWorkItem200JSONResponse(out), nil
}
