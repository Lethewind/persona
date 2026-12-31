package models

import (
	"cmp"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExecutionRoutes are the four dimensions' routes (docs/assistant/execution-spec.md "Routes"):
//
//	GET    /api/v1/execution/channels              the managed channels and their rollback points (ChannelCatalogView)
//	PUT    /api/v1/execution/channels/{name}       save one (ChannelConfig, optional "revision"); {ok, channel, revision}
//	DELETE /api/v1/execution/channels/{name}       remove one (?revision=); {ok, revision}
//	POST   /api/v1/execution/channels/rollback     restore a point ({revision}, none: the newest); {ok, revision}
//	POST   /api/v1/execution/channels/{name}/rotate-key  read the key's reference again ({revision}?); {ok, channel, revision, changed}
//	POST   /api/v1/execution/channels/{name}/refresh-models  read its models again ({revision}?); {ok, revision, discovery}
//	GET    /api/v1/execution/catalog               the declarations (ExecutionCatalog); ?machine= adds every alias's verdict there
//	POST   /api/v1/execution/validate              one combination's verdict (ExecutionValidateRequest → CombinationVerdict)
//
// The reads take any role; a change takes a full one. No change stops a running session.
func (s *Component) ExecutionRoutes() {
	full := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !requestrole.Full(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-execution.err_role"))
				return
			}
			fn(w, r)
		}
	}
	changed := func(w http.ResponseWriter, r *http.Request, err error, out map[string]any) {
		switch {
		case errors.Is(err, ErrChannelRevision):
			apierr.Write(w, http.StatusConflict, channelErr(err))
		case errors.Is(err, errChannelNotFound), errors.Is(err, errChannelNoRollback):
			apierr.Write(w, http.StatusNotFound, channelErr(err))
		case errors.Is(err, errManagedLaunchersRead):
			apierr.Write(w, http.StatusInternalServerError, err)
		case err != nil:
			apierr.Write(w, http.StatusBadRequest, err)
		default:
			v, verr := s.ChannelCatalogView(r.Context())
			if verr != nil {
				apierr.Write(w, http.StatusInternalServerError, verr)
				return
			}
			out["ok"], out["revision"] = true, v.Revision
			apierr.WriteJSON(w, out)
		}
	}
	s.host.Handle("GET /api/v1/execution/channels", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.ChannelCatalogView(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})
	s.host.Handle("GET /api/v1/execution/extension-channels", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.listExtensionModelChannels(r.Context(), assistantwire.PluginsModelChannelsParams{
			IncludeSpecs: r.URL.Query().Get("include_specs") == "1",
		})
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
	s.host.Handle("PUT /api/v1/execution/channels/{name}", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			proto.ChannelConfig
			Proxy *string `json:"proxy,omitempty"`
			// proxy_changed:false marks an unchanged proxy. Its presence matters when proxy is omitted: old Android
			// clients omit a cleared field without this flag, and that full-PUT omission must clear the stored proxy.
			ProxyChanged *bool `json:"proxy_changed,omitempty"`
			// Revision, when given, is the catalog's revision the change was made on: another change since is refused.
			Revision *int64 `json:"revision,omitempty"`
		}
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.Name = r.PathValue("name")
		cfg := in.ChannelConfig
		if in.Proxy != nil {
			cfg.Proxy = *in.Proxy
		}
		err := s.saveChannel(r.Context(), cfg, in.Revision, in.Proxy, in.ProxyChanged)
		out := map[string]any{}
		if err == nil {
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == strings.TrimSpace(in.Name) {
						out["channel"] = s.channelConfigView(c, s.RuntimeCaps(r.Context()))
					}
				}
			}
		}
		changed(w, r, err, out)
	}))
	s.host.Handle("DELETE /api/v1/execution/channels/{name}", full(func(w http.ResponseWriter, r *http.Request) {
		revision, ok := queryRevision(r)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.err_channel_revision"))
			return
		}
		changed(w, r, s.deleteChannel(r.Context(), r.PathValue("name"), revision), map[string]any{})
	}))
	s.host.Handle("POST /api/v1/execution/channels/rollback", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			// Revision is the point to restore; none: the newest.
			Revision *int64 `json:"revision,omitempty"`
		}
		if r.ContentLength != 0 {
			if err := decodeBody(w, r, &in, 1<<12); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		changed(w, r, s.rollbackChannels(r.Context(), in.Revision), map[string]any{})
	}))
	s.host.Handle("POST /api/v1/execution/channels/{name}/rotate-key", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			// Revision, when given, is the catalog's revision the rotation was asked on.
			Revision *int64 `json:"revision,omitempty"`
		}
		if r.ContentLength != 0 {
			if err := decodeBody(w, r, &in, 1<<12); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		name := r.PathValue("name")
		differs, err := s.rotateChannelKey(r.Context(), name, in.Revision)
		var se *SecretResolutionError
		switch {
		case errors.As(err, &se):
			writeKeyRefreshError(w, se, "", true)
			return
		case errors.Is(err, errChannelKeyManual):
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.err_rotate_manual", i18n.Args{"channel": name}))
			return
		}
		out := map[string]any{"changed": differs}
		if err == nil {
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == name {
						out["channel"] = s.channelConfigView(c, s.RuntimeCaps(r.Context()))
					}
				}
			}
		}
		changed(w, r, err, out)
	}))
	s.host.Handle("POST /api/v1/execution/channels/{name}/refresh-models", full(func(w http.ResponseWriter, r *http.Request) {
		var in channelRefreshRequest
		if r.ContentLength != 0 {
			if err := decodeBody(w, r, &in, 1<<12); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		name := r.PathValue("name")
		err := s.RefreshChannelModels(r.Context(), name, in.Revision)
		out := map[string]any{}
		if err == nil {
			// What the refresh kept of what the upstream listed, so the client can say it when the filter or the
			// channel's limit left models out (the same report stays on the channel's model_policy.last_discovery).
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == name && c.ModelPolicy != nil && c.ModelPolicy.LastDiscovery != nil {
						out["discovery"] = *c.ModelPolicy.LastDiscovery
					}
				}
			}
		}
		changed(w, r, err, out)
	}))
	s.host.Handle("POST /api/v1/execution/channels/{name}/adopt-extension", full(func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.AdoptExtensionChannelRequest
		if err := decodeBody(w, r, &in, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		name := strings.TrimSpace(r.PathValue("name"))
		err := s.AdoptExtensionChannel(r.Context(), name, in)
		out := map[string]any{}
		if err == nil {
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == name {
						out["channel"] = s.channelConfigView(c, s.RuntimeCaps(r.Context()))
					}
				}
			}
		}
		changed(w, r, err, out)
	}))
	s.host.Handle("POST /api/v1/execution/channels/{name}/sync-extension", full(func(w http.ResponseWriter, r *http.Request) {
		var in channelRefreshRequest
		if r.ContentLength != 0 {
			if err := decodeBody(w, r, &in, 1<<12); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		name := r.PathValue("name")
		differs, health, err := s.SyncExtensionChannel(r.Context(), name, in.Revision)
		if errors.Is(err, errChannelNotExtension) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.err_channel_not_extension", i18n.Args{"channel": name}))
			return
		}
		out := map[string]any{"changed": differs, "health_state": health}
		if err == nil {
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == name {
						out["channel"] = s.channelConfigView(c, s.RuntimeCaps(r.Context()))
					}
				}
			}
		}
		changed(w, r, err, out)
	}))
	s.host.Handle("POST /api/v1/execution/channels/{name}/detach-extension", full(func(w http.ResponseWriter, r *http.Request) {
		var in channelRefreshRequest
		if r.ContentLength != 0 {
			if err := decodeBody(w, r, &in, 1<<12); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		name := r.PathValue("name")
		err := s.detachExtensionChannel(r.Context(), name, in.Revision)
		if errors.Is(err, errChannelNotExtension) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.err_channel_not_extension", i18n.Args{"channel": name}))
			return
		}
		out := map[string]any{}
		if err == nil {
			if catalog, rerr := s.ReadChannelCatalog(r.Context()); rerr == nil {
				for _, c := range catalog {
					if c.Name == name {
						out["channel"] = s.channelConfigView(c, s.RuntimeCaps(r.Context()))
					}
				}
			}
		}
		changed(w, r, err, out)
	}))

	s.host.Handle("GET /api/v1/execution/catalog", func(w http.ResponseWriter, r *http.Request) {
		purpose := strings.TrimSpace(r.URL.Query().Get("purpose"))
		d := s.ExecDeclFor(r.Context(), purpose)
		machine := strings.TrimSpace(r.URL.Query().Get("machine"))
		apierr.WriteJSON(w, d.executionCatalog(machine, s.host.RequestLang(r)))
	})
	s.host.Handle("POST /api/v1/execution/validate", func(w http.ResponseWriter, r *http.Request) {
		var in proto.ExecutionValidateRequest
		if err := decodeBody(w, r, &in, 1<<14); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		purpose := cmp.Or(strings.TrimSpace(in.Purpose), strings.TrimSpace(r.URL.Query().Get("purpose")))
		d := s.ExecDeclFor(r.Context(), purpose)
		machine := strings.TrimSpace(in.Machine)
		v := d.Resolve(in.Spec, machine)
		out := v.ProtoVerdict(s.host.RequestLang(r))
		if in.From != nil && !v.Blocked() {
			from, to := *in.From, v.Spec
			out.SwitchLevel = d.ClassifySwitch(
				ConversationExecution{Machine: machine, Runtime: from.Runtime, Channel: from.Channel, Model: from.Model, Effort: from.Effort},
				ConversationExecution{Machine: machine, Runtime: to.Runtime, Channel: to.Channel, Model: to.Model, Effort: to.Effort})
		}
		apierr.WriteJSON(w, out)
	})
	s.host.Handle("GET /api/v1/execution/discovered", func(w http.ResponseWriter, r *http.Request) {
		machine := strings.TrimSpace(r.URL.Query().Get("machine"))
		apierr.WriteJSON(w, s.DiscoveredToolsView(r.Context(), machine))
	})
	s.host.Handle("PUT /api/v1/execution/discovered", full(func(w http.ResponseWriter, r *http.Request) {
		var in putDiscoveredRequest
		if err := decodeBody(w, r, &in, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		out, err := s.updateDiscoveredOptIn(r.Context(), in)
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, errInvalidDiscoveredRequest):
				status = http.StatusBadRequest
			case errors.Is(err, errOptInUnread):
				status = http.StatusConflict // the apps show their own line for a 5xx, not this one
			}
			apierr.Write(w, status, err)
			return
		}
		apierr.WriteJSON(w, out)
	}))
}

// queryRevision is the ?revision= of a change: nil when none is given, false when it is not a number.
func queryRevision(r *http.Request) (*int64, bool) {
	q := strings.TrimSpace(r.URL.Query().Get("revision"))
	if q == "" {
		return nil, true
	}
	n, err := strconv.ParseInt(q, 10, 64)
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

// channelRefreshRequest optionally rejects a refresh on an out-of-date catalog.
type channelRefreshRequest struct {
	Revision *int64 `json:"revision,omitempty"`
}
