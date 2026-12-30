package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/integrationscompat"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ---- the app's interface (relayed by the hub, assistantwire.Routes) ----

func (s *Service) channelRoutes() {
	handle := func(pattern string, fn http.HandlerFunc) {
		s.handle(pattern, func(w http.ResponseWriter, r *http.Request) { fn(w, withRequestLang(r)) })
	}
	handle("GET /api/v1/channels", func(w http.ResponseWriter, r *http.Request) {
		if err := s.ensureSettingsReadable(r.Context()); err != nil {
			writeChannelReadError(w, err)
			return
		}
		list, err := s.channelList(r.Context())
		if err != nil {
			writeChannelReadError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"channels": list})
	})
	handle("GET /api/v1/channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.ensureSettingsReadable(r.Context()); err != nil {
			writeChannelReadError(w, err)
			return
		}
		d, ok, err := s.channelDetail(r.Context(), r.PathValue("id"))
		switch {
		case err != nil:
			writeChannelReadError(w, err)
		case !ok:
			apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("no such channel"))
		default:
			apierr.WriteJSON(w, d)
		}
	})
	full := func(f func(w http.ResponseWriter, r *http.Request, v channel.View)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, errors.New("this device can only read and answer"))
				return
			}
			if err := s.ensureSettingsReadable(r.Context()); err != nil {
				writeChannelReadError(w, err)
				return
			}
			read, ok, err := s.channelView(r.Context(), r.PathValue("id"))
			if !s.checkChannelWritable(w, r, read.view, ok, err) {
				return
			}
			f(w, r, read.view)
		}
	}
	handle("PUT /api/v1/channels/{id}", full(s.putChannel))
	handle("DELETE /api/v1/channels/{id}/binding", full(func(w http.ResponseWriter, r *http.Request, v channel.View) {
		ctx := r.Context()
		var err error
		s.channels().WhileSettled(func() {
			if err = s.appCall(ctx, AppChannels, ChannelsUnbind, map[string]any{"channel": v.ID}, nil); err != nil {
				return
			}
			err = s.channels().Unbound(v.ID)
			if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
				s.larkModule().Unpaired()
			}
			s.channels().ForgetList()
		})
		if err != nil {
			apierr.Write(w, http.StatusBadGateway, err)
			return
		}
		detail, _, err := s.channelDetail(ctx, v.ID)
		if err != nil {
			writeChannelReadError(w, err)
			return
		}
		apierr.WriteJSON(w, detail)
	}))
	handle("POST /api/v1/channels/{id}/test", full(func(w http.ResponseWriter, r *http.Request, v channel.View) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		res, err := s.testChannel(ctx, v)
		if err != nil {
			var nc notConnectedError
			if errors.As(err, &nc) {
				apierr.WriteCode(w, http.StatusConflict, "not_connected", errors.New(nc.Error()))
				return
			}
			if msg, ok := cannotSendMessage(err); ok {
				if msg == "" {
					msg = i18n.T(s.botLang(r.Context()), "assistant-channels.cannot_send", i18n.Args{"name": v.Name})
				}
				apierr.WriteCode(w, http.StatusConflict, channel.CodeCannotSend, errors.New(msg))
				return
			}
			apierr.Write(w, http.StatusBadGateway, err)
			return
		}
		apierr.WriteJSON(w, res)
	}))
}

func channelReadOnly(v channel.View) bool { return v.ReadOnly || v.Source == channel.SourceMarket }

func (s *Service) checkChannelWritable(w http.ResponseWriter, r *http.Request, v channel.View, found bool, err error) bool {
	switch {
	case err != nil:
		writeChannelReadError(w, err)
	case !found:
		apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("no such channel"))
	case channelReadOnly(v):
		apierr.WriteCode(w, http.StatusConflict, "read_only", errors.New(i18n.T(s.botLang(r.Context()), "assistant-channels.not_set_here", i18n.Args{"name": v.Name})))
	default:
		return true
	}
	return false
}

func (s *Service) putChannel(w http.ResponseWriter, r *http.Request, snapshot channel.View) {
	var in struct {
		channelUpdate
		ExpectedRevision json.RawMessage `json:"expected_revision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	expected, err := integrationscompat.ChannelExpectedRevision(in.ExpectedRevision, snapshot.Revision)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}

	if saved, ok := s.commitChannelUpdate(w, r, snapshot.ID, expected, in.channelUpdate); ok {
		apierr.WriteJSON(w, s.channelDetailFrom(r.Context(), saved))
	}
}

func (s *Service) commitChannelUpdate(w http.ResponseWriter, r *http.Request, id string, expected string, in channelUpdate) (read channelRead, ok bool) {
	s.channels().WhileSettled(func() { read, ok = s.commitChannelUpdateSettled(w, r, id, expected, in) })
	return read, ok
}

func (s *Service) commitChannelUpdateSettled(w http.ResponseWriter, r *http.Request, id string, expected string, in channelUpdate) (channelRead, bool) {
	ctx := r.Context()
	read, found, err := s.channelViewSettled(ctx, id)
	if !s.checkChannelWritable(w, r, read.view, found, err) {
		return channelRead{}, false
	}
	if expected != read.view.Revision {
		apierr.WriteCode(w, http.StatusConflict, "settings_moved", i18n.Err("extension-status.settings_moved"))
		return channelRead{}, false
	}
	changesTransport := in.Enabled != nil || (read.view.Source == channel.SourceBuiltin && len(in.Features) > 0)
	err = s.updateChannelFields(ctx, read.view, in)
	if changesTransport {
		s.channels().ForgetList()
	}
	if err != nil {
		writeChannelUpdateError(w, err)
		return channelRead{}, false
	}
	if changesTransport {
		read, found, err = s.channelViewSettled(ctx, id)
		if err == nil && !found {
			apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("no such channel"))
			return channelRead{}, false
		}
	} else {
		read.view, read.settings, err = s.channelViewWithRevision(ctx, read.view)
	}
	if err != nil {
		writeChannelReadError(w, err)
		return channelRead{}, false
	}
	return read, true
}

func writeChannelUpdateError(w http.ResponseWriter, err error) {
	var re *rpc.Error
	switch {
	case errors.Is(err, channelbook.ErrSettingsWrite):
		apierr.Write(w, http.StatusServiceUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
	case errors.Is(err, channelpace.ErrStateUnread):
		apierr.Write(w, http.StatusServiceUnavailable, err)
	case errors.As(err, &re) && re.Code == assistantwire.CodeNeedsTriageModel:
		apierr.WriteCode(w, http.StatusConflict, re.Code, errors.New(re.Message))
	default:
		apierr.WriteCode(w, http.StatusBadRequest, "invalid", err)
	}
}

func writeChannelReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, errAssistantSettingsUnread) || errors.Is(err, channelpace.ErrStateUnread) {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	apierr.Write(w, http.StatusBadGateway, err)
}

type channelUpdate struct {
	Enabled         *bool                    `json:"enabled"`
	Target          *channel.Target          `json:"target"`
	ThreadMode      *channel.ThreadMode      `json:"thread_mode"`
	ThreadIdleHours *int                     `json:"thread_idle_hours"`
	PrivatePolicy   *channel.PrivatePolicy   `json:"private_policy"`
	GroupPolicy     *channel.GroupPolicy     `json:"group_policy"`
	GroupOverrides  *[]channel.GroupOverride `json:"group_overrides"`
	Features        map[string]bool          `json:"features"`
}

// updateChannel applies the app's changes: only what is given.
func (s *Service) updateChannel(ctx context.Context, v channel.View, enabled *bool, target *channel.Target, features map[string]bool) (err error) {
	s.channels().WhileSettled(func() {
		err = s.updateChannelFields(ctx, v, channelUpdate{Enabled: enabled, Target: target, Features: features})
	})
	return err
}

// updateChannelFields writes a checked snapshot inside channelbook.Book.WhileSettled.
func (s *Service) updateChannelFields(ctx context.Context, v channel.View, in channelUpdate) error {
	enabled, target, threadMode, threadIdleHours, features := in.Enabled, in.Target, in.ThreadMode, in.ThreadIdleHours, in.Features
	privatePolicy, groupPolicy, groupOverrides := in.PrivatePolicy, in.GroupPolicy, in.GroupOverrides
	l := s.botLang(ctx)
	if target != nil {
		if err := target.Check(); err != nil {
			return err
		}
		if target.Kind == channel.TargetConversation && !s.isAssistantConversation(ctx, target.MachineID, target.SessionID) {
			return errors.New(i18n.T(l, "assistant-channels.assistant_chats_only"))
		}
	}
	if threadMode != nil {
		if err := threadMode.Check(); err != nil {
			return err
		}
	}
	if threadIdleHours != nil {
		if err := channel.CheckThreadIdleHours(*threadIdleHours); err != nil {
			return err
		}
	}
	if err := channelroute.ValidatePolicyInput(privatePolicy, groupPolicy, groupOverrides); err != nil {
		return err
	}
	known := map[string]bool{}
	for _, f := range v.Features {
		known[f.ID] = true
	}
	for id := range features {
		if !known[id] {
			return errors.New(i18n.T(l, "assistant-channels.no_feature", i18n.Args{"name": v.Name, "feature": id}))
		}
	}
	if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
		if threadMode != nil || threadIdleHours != nil || privatePolicy != nil || groupPolicy != nil || groupOverrides != nil {
			return errors.New("thread_mode and thread_idle_hours are only supported for extension channels")
		}
	} else if v.Source != channel.SourcePlugin {
		return errors.New(i18n.T(l, "assistant-channels.not_set_here", i18n.Args{"name": v.Name}))
	}
	if err := s.channels().Readable(ctx); err != nil {
		return err
	}
	if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM || enabled != nil {
		var err error
		if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
			err = s.updateFeishuChannel(ctx, enabled, target, features)
		} else {
			err = s.appCall(ctx, AppChannels, ChannelsEnable, map[string]any{"channel": v.ID, "on": *enabled}, nil)
		}
		if err != nil {
			return err
		}
	}
	return s.channels().Update(ctx, v, channelbook.NewChange(target, features).
		Threads(threadMode, threadIdleHours).Policies(privatePolicy, groupPolicy, groupOverrides))
}

type channelTestResult struct {
	OK        bool   `json:"ok"`
	ReplyOnly bool   `json:"reply_only,omitempty"`
	Note      string `json:"note,omitempty"`
}

type cannotSendError struct {
	msg string
}

func (e cannotSendError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return pushrefuse.ErrCannotSend.Error()
}

func (e cannotSendError) Unwrap() error { return pushrefuse.ErrCannotSend }

type notConnectedError struct {
	msg string
}

func (e notConnectedError) Error() string { return e.msg }

func cannotSendMessage(err error) (string, bool) {
	var cs cannotSendError
	if errors.As(err, &cs) {
		return sanitizeCannotSendReason(cs.msg), true
	}
	if errors.Is(err, pushrefuse.ErrCannotSend) || errors.Is(err, channel.ErrCannotSend) {
		return sanitizeCannotSendReason(err.Error()), true
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == CodeCannotSend || re.Code == channel.CodeCannotSend) {
		return sanitizeCannotSendReason(re.Message), true
	}
	return "", false
}

func sanitizeCannotSendReason(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" || msg == pushrefuse.ErrCannotSend.Error() || msg == channel.ErrCannotSend.Error() {
		return ""
	}
	return msg
}

// testChannel sends the owner (only them) a line, to see the channel reaches them; for reply-only channels, it verifies
// connectivity/readiness without invoking proactive channel.send.
func (s *Service) testChannel(ctx context.Context, v channel.View) (channelTestResult, error) {
	l := s.botLang(ctx)
	if !v.Enabled || v.State != channel.StateConnected {
		if v.State == channel.StateError && strings.TrimSpace(v.Error) != "" {
			return channelTestResult{}, notConnectedError{msg: strings.TrimSpace(v.Error)}
		}
		return channelTestResult{}, notConnectedError{msg: i18n.T(l, "assistant-channels.not_connected", i18n.Args{"name": v.Name})}
	}
	if v.Capabilities.ReplyOnly {
		return channelTestResult{
			OK:        true,
			ReplyOnly: true,
			Note:      i18n.T(l, "assistant-channels.reply_only_test_ok", i18n.Args{"name": v.Name}),
		}, nil
	}
	if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
		if err := s.appCall(ctx, AppFeishu, FeishuTest, map[string]any{}, nil); err != nil {
			return channelTestResult{}, err
		}
		return channelTestResult{OK: true}, nil
	}
	if err := s.channelTell(ctx, v.ID, "", i18n.T(l, "assistant-channels.test_message"), channel.OutNote); err != nil {
		return channelTestResult{}, err
	}
	return channelTestResult{OK: true}, nil
}
