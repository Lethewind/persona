package runtimeextras

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type runtimeNavigationPage struct {
	Items   []proto.Item `json:"items"`
	History string       `json:"history"`
	ToSeq   int          `json:"to_seq"`
	More    *bool        `json:"more"`
}

// RuntimeNavigation implements bounded runtime InputPreviews and ItemsWindow navigation with generation validation.
type RuntimeNavigation struct {
	read        func(any) (json.RawMessage, error)
	validate    func() error
	tagEcho     func(sid string, items []proto.Item, allow func() bool) []proto.Item
	attachViews func(sid string, items []proto.Item, allow func() bool)
	annotate    func(sid string, items []proto.Item, allow func() bool)
	markLang    func([]proto.Item)
}

// NewRuntimeNavigation constructs a validated runtime navigation adapter.
func NewRuntimeNavigation(
	read func(any) (json.RawMessage, error),
	validate func() error,
	tagEcho func(sid string, items []proto.Item, allow func() bool) []proto.Item,
	attachViews func(sid string, items []proto.Item, allow func() bool),
	annotate func(sid string, items []proto.Item, allow func() bool),
	markLang func([]proto.Item),
) RuntimeNavigation {
	return RuntimeNavigation{read: read, validate: validate, tagEcho: tagEcho, attachViews: attachViews, annotate: annotate, markLang: markLang}
}

func (r RuntimeNavigation) allow() bool { return r.validate == nil || r.validate() == nil }

func runtimeNavUnavailable(ctx context.Context) error {
	return &rpc.Error{Code: "unsupported", Message: i18n.T(i18n.From(ctx), "chat-navigation.unavailable")}
}

func runtimeNavHistory(ctx context.Context, expected, actual string) error {
	if expected != "" && expected != actual {
		return &rpc.Error{Code: proto.CodeNavigationChanged, Message: i18n.T(i18n.From(ctx), "chat-navigation.history_changed")}
	}
	return nil
}

func (r RuntimeNavigation) page(ctx context.Context, params map[string]any) (runtimeNavigationPage, error) {
	var page runtimeNavigationPage
	if err := ctx.Err(); err != nil {
		return page, err
	}
	raw, err := r.read(params)
	if r.validate != nil {
		if verr := r.validate(); verr != nil {
			return page, verr
		}
	}
	if err != nil {
		return page, err
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return page, err
	}
	if page.Items == nil {
		return page, runtimeNavUnavailable(ctx)
	}
	return page, nil
}

func (r RuntimeNavigation) probe(ctx context.Context, sid string, before int) (runtimeNavigationPage, error) {
	params := map[string]any{"session_id": sid, "limit": 1, "lazy_images": true}
	if before > 0 {
		params["before_seq"] = before
	}
	page, err := r.page(ctx, params)
	if err != nil {
		return page, err
	}
	for _, it := range page.Items {
		if it.Seq <= 0 || (before > 0 && it.Seq >= before) {
			return page, runtimeNavUnavailable(ctx)
		}
		page.ToSeq = max(page.ToSeq, it.Seq)
	}
	if page.History == "" && (page.ToSeq > 0 || before > 0) {
		return page, runtimeNavUnavailable(ctx)
	}
	return page, nil
}

func (r RuntimeNavigation) rangePage(ctx context.Context, sid string, from, through int, history string) (runtimeNavigationPage, error) {
	page, err := r.page(ctx, map[string]any{
		"session_id": sid, "from_seq": from, "through_seq": through, "lazy_images": true,
	})
	if err != nil {
		return page, err
	}
	if page.More == nil || *page.More {
		return page, runtimeNavUnavailable(ctx)
	}
	if page.History != "" {
		if err := runtimeNavHistory(ctx, history, page.History); err != nil {
			return page, err
		}
	}
	for _, it := range page.Items {
		if it.Seq < from || it.Seq > through {
			return page, runtimeNavUnavailable(ctx)
		}
	}
	sort.SliceStable(page.Items, func(i, j int) bool { return page.Items[i].Seq < page.Items[j].Seq })
	if r.tagEcho != nil {
		page.Items = r.tagEcho(sid, page.Items, r.allow)
	}
	if r.validate != nil {
		if verr := r.validate(); verr != nil {
			return page, verr
		}
	}
	return page, nil
}

func (r RuntimeNavigation) verify(ctx context.Context, sid string, before int, history string) error {
	page, err := r.probe(ctx, sid, before)
	if err != nil {
		return err
	}
	return runtimeNavHistory(ctx, history, page.History)
}

func (r RuntimeNavigation) InputPreviews(ctx context.Context, p proto.InputPreviewRequest) (proto.InputPreviews, error) {
	sid := string(p.SessionID)
	tail, err := r.probe(ctx, sid, p.BeforeSeq)
	if err != nil {
		return proto.InputPreviews{}, err
	}
	if err := runtimeNavHistory(ctx, p.History, tail.History); err != nil {
		return proto.InputPreviews{}, err
	}
	verify := false
	out, err := transcript.ReadInputPreviews(ctx, p, tail.History, func(from, through int) ([]proto.Item, error) {
		through = min(tail.ToSeq, through)
		if through < from {
			return nil, nil
		}
		page, err := r.rangePage(ctx, sid, from, through, tail.History)
		verify = verify || page.History == ""
		return page.Items, err
	})
	if err == nil && verify {
		err = r.verify(ctx, sid, p.BeforeSeq, tail.History)
	}
	return out, err
}

func (r RuntimeNavigation) ItemsWindow(ctx context.Context, p proto.ItemsWindowRequest) (proto.ItemsWindow, error) {
	sid := string(p.SessionID)
	tail, err := r.probe(ctx, sid, p.BeforeSeq)
	if err != nil {
		return proto.ItemsWindow{}, err
	}
	if err := runtimeNavHistory(ctx, p.History, tail.History); err != nil {
		return proto.ItemsWindow{}, err
	}
	end := tail.ToSeq
	if p.BeforeSeq > 0 {
		end = p.BeforeSeq - 1
	}
	from, to := min(p.FromSeq-1, end), min(p.ThroughSeq, end)
	out := proto.ItemsWindow{Items: []proto.Item{}, History: tail.History, FromSeq: from, ToSeq: to,
		HasMore: from > 0, MoreAfter: to < end}
	if from == to {
		return out, nil
	}
	page, err := r.rangePage(ctx, sid, from+1, to, tail.History)
	if err != nil {
		return proto.ItemsWindow{}, err
	}
	if page.History == "" {
		if err := r.verify(ctx, sid, p.BeforeSeq, tail.History); err != nil {
			return proto.ItemsWindow{}, err
		}
	}
	if r.validate != nil {
		if verr := r.validate(); verr != nil {
			return proto.ItemsWindow{}, verr
		}
	}
	out.Items = proto.WithoutImageData(page.Items)
	if r.attachViews != nil {
		r.attachViews(sid, out.Items, r.allow)
	}
	if r.annotate != nil {
		r.annotate(sid, out.Items, r.allow)
	}
	if r.validate != nil {
		if verr := r.validate(); verr != nil {
			return proto.ItemsWindow{}, verr
		}
	}
	if r.markLang != nil {
		r.markLang(out.Items)
	}
	return out, nil
}
