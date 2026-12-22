package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
)

type preparedRequest struct {
	original     session.Request
	base         session.Request
	final        session.Request
	view         *reqlog.CompactionView
	expectedHash string
	rejectedHash string
}

type requestBudget interface {
	CheckRequestBudget(session.Request, reqlog.Composition) error
}

type RequestInfo struct {
	session.ModelNeed
	SessionID string
	Retried   bool
}

type requestInfoKey struct{}

func (a *Agent) requestContext(ctx context.Context, need *session.ModelNeed, retried bool) context.Context {
	if a.ContextMW == nil && a.ModelMW == nil {
		return ctx
	}
	return context.WithValue(ctx, requestInfoKey{}, RequestInfo{ModelNeed: *need, SessionID: a.SessionID, Retried: retried})
}

func RequestInfoFrom(ctx context.Context) RequestInfo {
	info, _ := ctx.Value(requestInfoKey{}).(RequestInfo)
	return info
}

func decodeRequestJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if len(bytes.TrimSpace(data[decoder.InputOffset():])) > 0 {
		return errors.New("request: 多余的 JSON 数据")
	}
	return nil
}

func cloneValue(value *any) error {
	switch typed := (*value).(type) {
	case nil, string, bool, float64, json.Number:
		return nil
	case json.RawMessage:
		*value = slices.Clone(typed)
		return nil
	}
	encoded, err := json.Marshal(*value)
	if err != nil {
		return err
	}
	*value = nil
	return decodeRequestJSON(encoded, value)
}

func copyPointer[Value any](source *Value) *Value {
	if source == nil {
		return nil
	}
	return new(*source)
}

func cloneRequest(request session.Request) (session.Request, error) {
	request.System = slices.Clone(request.System)
	request.Tools = slices.Clone(request.Tools)
	for index := range request.Tools {
		request.Tools[index].Schema = slices.Clone(request.Tools[index].Schema)
	}
	params := &request.Params
	params.Temperature = copyPointer(params.Temperature)
	params.MaxTokens = copyPointer(params.MaxTokens)
	params.ToolChoice = copyPointer(params.ToolChoice)
	params.Reasoning = copyPointer(params.Reasoning)
	params.Extra = slices.Clone(params.Extra)
	for index := range params.Extra {
		if err := cloneValue(&params.Extra[index].Value); err != nil {
			return session.Request{}, err
		}
	}
	request.Messages = slices.Clone(request.Messages)
	for index := range request.Messages {
		message := &request.Messages[index]
		message.Content = slices.Clone(message.Content)
		for offset := range message.Content {
			part := &message.Content[offset]
			part.Media = copyPointer(part.Media)
			if err := cloneValue(&part.Data); err != nil {
				return session.Request{}, err
			}
			if err := cloneValue(&part.Raw); err != nil {
				return session.Request{}, err
			}
		}
		message.ToolCalls = slices.Clone(message.ToolCalls)
		for offset := range message.ToolCalls {
			message.ToolCalls[offset].Args = slices.Clone(message.ToolCalls[offset].Args)
		}
		message.Reasoning = slices.Clone(message.Reasoning)
		for offset := range message.Reasoning {
			block := &message.Reasoning[offset]
			block.Text = copyPointer(block.Text)
			if err := cloneValue(&block.Opaque); err != nil {
				return session.Request{}, err
			}
		}
	}
	return request, nil
}

func (a *Agent) prepareRequest(ctx context.Context, force bool) (*preparedRequest, error) {
	prepared := &preparedRequest{}
	recovered, record := a.resumed.req, a.resumed.record
	a.resumed.req, a.resumed.record = nil, nil
	var err error
	if recovered != nil {
		prepared.view = record.View
		prepared.expectedHash = record.FinalHash
	} else {
		prepared.view, err = a.planCompaction(ctx, force)
		if err != nil || (force && prepared.view == nil) {
			return nil, err
		}
		if err = a.injectStatuses(prepared.view); err != nil {
			return nil, err
		}
	}
	history := a.Core.Context()
	if view := prepared.view; view != nil {
		prepared.original, err = session.BuildWithCompaction(history, view.Summary, view.Upto)
	} else {
		prepared.original, err = session.BuildRequest(history)
	}
	if err != nil {
		return nil, err
	}
	prepared.base = prepared.original
	if recovered != nil {
		prepared.final = *recovered
		if record.Render != nil {
			prepared.base.Messages = recovered.Messages[:record.Render.Prefix]
		}
		return prepared, nil
	}
	if a.ContextMW != nil {
		working, err := cloneRequest(prepared.original)
		if err != nil {
			return nil, err
		}
		out, err := a.ContextMW.Build(ctx, &working, func(_ context.Context, rendered *session.Request) (*session.Request, error) {
			return rendered, nil
		})
		if err != nil {
			return nil, err
		}
		if out == nil {
			return nil, errors.New("context: 未返回渲染请求")
		}
		prepared.base.Messages = out.Messages
	}
	prepared.final = prepared.base
	return prepared, nil
}
