package hub

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/memtrim"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relayHTTP adapts manager-owned routes to http.request and replaces caller metadata with the hub's authenticated values.

func init() { handleBusEvent(assistantwire.EventBroadcast, (*Hub).busBroadcast) }

// busHTTPLimit bounds a forwarded request's body (a message on the bus is at most 64 MiB, base64 included).
const busHTTPLimit = 32 << 20

// hopHeaders are not passed on either way: they are about one connection, not the request.
var hopHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Te": true, "Trailer": true, "Transfer-Encoding": true,
	"Upgrade": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Content-Length": true}

// strippedRelayHeaders are never forwarded from callers: only the authenticated hub supplies caller metadata,
// and hub credentials (Authorization, Cookie, CSRF tokens) never leave the hub boundary.
var strippedRelayHeaders = []string{
	"Authorization", "Cookie", "X-Persona-Csrf", compat.HeaderName("X-Persona-CSRF"),
	assistantwire.RoleHeader, assistantwire.ExtensionHeader, assistantwire.AdminHeader,
	assistantwire.DeviceNameHeader, assistantwire.DeviceIDHeader, assistantwire.ClientHeader, assistantwire.PersonHeader,
	assistantwire.UIPlacementHubHeader, assistantwire.HealthCatalogHeader, assistantwire.ConversationPinsHeader,
	extwire.HeaderVoiceOriginDevice,
	"Traceparent", "Tracestate", causaltrace.HeaderLineageID,
}

// forwardHTTP passes r on to manager id as http.request and writes its answer.
func (h *Hub) forwardHTTP(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, false, false)
}

func (h *Hub) forwardAdminHTTP(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, false, true)
}

// forwardSend preserves an uncertain delivery outcome after dispatch.
func (h *Hub) forwardSend(w http.ResponseWriter, r *http.Request, id string) {
	h.relayHTTP(w, r, id, true, false)
}

// errSendInDoubt is what forwardSend answers when it can't tell whether the request was done.
var errSendInDoubt = i18n.Err("hub-bus_forward.send_in_doubt")

// readRelayed enforces the route limit on actual bytes and treats Content-Length as a hint.
func readRelayed(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	limit, size := relayLimit(r), r.ContentLength
	if size > limit {
		size = -1
	}
	return readRelayBytes(http.MaxBytesReader(w, r.Body, limit), size)
}

func relayLimit(r *http.Request) int64 {
	if isUIPlacementsRoute(r.Pattern) {
		return assistantwire.UIPlacementBodyMax
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case assistantwire.StarredImportPath, assistantwire.StarredImportPreviewPath:
			return assistantwire.StarredImportBodyMax
		case assistantwire.AiSearchPath:
			return assistantwire.AiSearchBodyMax
		case assistantwire.ModelOverrideResetPath:
			return assistantwire.ModelOverrideResetBodyMax
		case assistantwire.ModelOverrideRestorePath:
			return assistantwire.ModelOverrideRestoreBodyMax
		case assistantwire.ModelSwitchAllPath:
			return assistantwire.ModelSwitchAllBodyMax
		}
	}
	return busHTTPLimit
}

// readRelayBytes delays large allocations until input arrives.
func readRelayBytes(r io.Reader, size int64) ([]byte, error) {
	if size >= 0 && size < bus.BodyChunk {
		return fillRelayBytes(r, make([]byte, size+1), 0)
	}
	first := relayChunks.Get().(*[bus.BodyChunk]byte)
	n, err := readRelayBlock(r, first[:inlineBlock])
	if err != nil {
		defer relayChunks.Put(first)
		if err == io.EOF {
			err = nil
		}
		return bytes.Clone(first[:n]), err
	}

	// Reserve at most two declared-size buffers, and only after receiving a block.
	if size >= bus.BodyChunk && size <= busHTTPLimit {
		select {
		case relayReservations <- struct{}{}:
			defer func() { <-relayReservations }()
			b := make([]byte, size+1)
			copy(b, first[:n])
			relayChunks.Put(first)
			b, err = fillRelayBytes(r, b, n)
			if int64(len(b))*2 < size {
				b = bytes.Clone(b)
			} // release an inflated reservation
			return b, err
		default:
		}
	}
	blocks := inlineRelayBody{blocks: []*[bus.BodyChunk]byte{first}, size: n}
	defer blocks.release()
	err = blocks.read(r)
	body := make([]byte, blocks.size)
	for i, b := range blocks.blocks {
		copy(body[i*inlineBlock:], b[:inlineBlock])
	}
	return body, err
}

func fillRelayBytes(src io.Reader, b []byte, offset int) ([]byte, error) {
	n, err := readRelayBlock(src, b[offset:])
	b = b[:offset+n]
	if err == io.EOF {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	tail, err := readRelayBytes(src, -1)
	return append(b, tail...), err
}

var relayReservations = make(chan struct{}, 2)

func readRelayBlock(r io.Reader, b []byte) (int, error) {
	for n := 0; ; {
		m, err := r.Read(b[n:])
		n += m
		if err != nil || n == len(b) {
			return n, err
		}
	}
}

// encodedHTTPBody appends a contiguous or pooled body directly to the outbound RPC line.
func encodedHTTPBody(req assistantwire.HTTPRequest, blocks *inlineRelayBody) any {
	body := req.Body
	size := len(body)
	if blocks != nil {
		size = blocks.size
	}
	if size == 0 {
		return req
	}
	req.Body = nil
	head, err := rpc.Marshal(req)
	if err != nil {
		return req // the RPC encoder reports the same invalid request metadata
	}
	head = head[:len(head)-1] // its closing brace; method and path are always there before the body
	const mid, tail = `,"body":"`, `"}`
	return rpc.Appended{
		Size: len(head) + len(mid) + base64.StdEncoding.EncodedLen(size) + len(tail),
		Append: func(b []byte) []byte {
			b = append(append(b, head...), mid...)
			if blocks == nil {
				b = base64.StdEncoding.AppendEncode(b, body)
			} else {
				for block := range blocks.chunks {
					b = base64.StdEncoding.AppendEncode(b, block)
				}
			}
			return append(b, tail...)
		},
	}
}

// inlineRelayBody keeps legacy uploads in pooled, base64-triplet-aligned blocks.
type inlineRelayBody struct {
	blocks []*[bus.BodyChunk]byte
	size   int
}

const inlineBlock = bus.BodyChunk - bus.BodyChunk%3

func (b *inlineRelayBody) read(src io.Reader) error {
	for {
		block := relayChunks.Get().(*[bus.BodyChunk]byte)
		b.blocks = append(b.blocks, block)
		n, err := readRelayBlock(src, block[:inlineBlock])
		b.size += n
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (b *inlineRelayBody) chunks(yield func([]byte) bool) {
	left := b.size
	for _, block := range b.blocks {
		n := min(left, inlineBlock)
		if n == 0 || !yield(block[:n]) {
			return
		}
		left -= n
	}
}

func (b *inlineRelayBody) release() {
	for _, block := range b.blocks {
		relayChunks.Put(block)
	}
}

var smallRelayBodies = sync.Pool{New: func() any { return new([4096]byte) }}

func relayHTTPTimeout(pattern string) time.Duration {
	switch pattern {
	case assistantwire.RouteBackendWorkspacePrepare, assistantwire.RouteTaskBackendWorkspacePrepare:
		return assistantwire.BackendWorkspacePrepareTimeout(nodeproto.TaskWorkspaceMaxRepositories)
	case assistantwire.RouteRepoMirrorSync:
		return nodeproto.RepoMirrorEnsureSeconds*time.Second + time.Minute
	default:
		return 5 * time.Minute
	}
}

// readsBusReply covers in-place body handling and the writers that capture replies for a merge or a receipt.
func readsBusReply(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/assistant/search",
		r.Method == http.MethodPost && path == assistantwire.AiSearchPath,
		strings.HasPrefix(path, "/api/v1/inbox"), strings.HasPrefix(path, "/api/v1/translate"),
		strings.HasPrefix(path, "/api/v1/machines/") && strings.HasSuffix(path, "/deploy"):
		return true
	case r.Method == http.MethodDelete:
		if id, ok := strings.CutPrefix(path, "/api/v1/assistant/conversations/"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
	}
	for {
		switch x := w.(type) {
		case *bufferedWriter, *clientOpWriter, *keptRecorder, *bufferedResponse:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = x.Unwrap()
		default:
			return false
		}
	}
}

// decodeBusReplyGzip restores identity before any headers are committed. A partial response's range is in encoded
// bytes, and a bodyless response has no gzip member to decode. h must already be canonicalized.
func decodeBusReplyGzip(res *assistantwire.HTTPResponse, h http.Header) error {
	codings := h.Values("Content-Encoding")
	if len(codings) != 1 || !strings.EqualFold(strings.TrimSpace(codings[0]), "gzip") ||
		len(res.Body) == 0 || res.Status == http.StatusPartialContent || h.Get("Content-Range") != "" {
		return nil
	}
	z, err := gzip.NewReader(bytes.NewReader(res.Body))
	if err != nil {
		return err
	}
	defer z.Close()
	body, err := io.ReadAll(io.LimitReader(z, bus.MaxMessage+1))
	defer memtrim.AfterLarge(len(body))
	if err != nil {
		return err
	}
	if len(body) > bus.MaxMessage {
		return errors.New("manager gzip response exceeds the decoded size limit")
	}
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	h.Del("Content-Digest")
	h.Del("Repr-Digest")
	h.Del("Content-MD5")
	if tag := h.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
		h.Set("ETag", "W/"+tag)
	}
	res.Header = h
	res.Body = body
	return nil
}

// relayQuery removes every query-authenticated credential while leaving each nonsecret parameter's original bytes,
// ordering, duplicates and encoding untouched. In particular, malformed nonsecret parameters are not silently lost.
func relayQuery(raw string) string {
	parts := strings.Split(raw, "&")
	kept := parts[:0]
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(key); err == nil && (decoded == "token" || decoded == urlSignParam) {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

func (h *Hub) relayHTTP(w http.ResponseWriter, r *http.Request, id string, send, admin bool) {
	large := r.Body != nil && r.Body != http.NoBody && r.ContentLength >= bodyStreamMin && r.ContentLength <= relayLimit(r) && r.Method != http.MethodDelete
	caller, direct := h.httpCaller(r.Context(), id, large)
	var body []byte
	var err error
	var legacy *inlineRelayBody
	switch {
	case direct:
	case large:
		legacy = new(inlineRelayBody)
		defer legacy.release()
		err = legacy.read(http.MaxBytesReader(w, r.Body, relayLimit(r)))
		defer memtrim.AfterLarge(legacy.size)
	case r.Body != nil && r.ContentLength > 0 && r.ContentLength < 4096:
		block := smallRelayBodies.Get().(*[4096]byte)
		defer smallRelayBodies.Put(block)
		src := http.MaxBytesReader(w, r.Body, relayLimit(r))
		body, err = fillRelayBytes(src, block[:r.ContentLength+1], 0)
		defer memtrim.AfterLarge(len(body))
	default:
		body, err = readRelayed(w, r)
		defer memtrim.AfterLarge(len(body))
	}
	if err != nil {
		writeBodyErr(w, err, err)
		return
	}
	hdr := assistantwire.CanonicalizeHeader(r.Header)
	acceptsClientGzip := acceptsGzip(hdr.Values("Accept-Encoding"))
	for name := range hopHeaders {
		hdr.Del(name)
	}
	for _, name := range strippedRelayHeaders {
		hdr.Del(name)
	}
	if isUIPlacementsRoute(r.Pattern) {
		hdr.Set(assistantwire.UIPlacementHubHeader, h.hubID())
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations" {
		r = h.withVerifiedVoiceOrigin(r)
	}
	ctx := r.Context()
	p := principalOf(ctx)
	set := func(key, value string) {
		if value != "" {
			hdr.Set(key, value)
		}
	}
	hdr.Set(assistantwire.RoleHeader, p.Role)
	if r.URL.Path == "/api/v1/assistant" && p.Role == roleFull && p.Extension == "" {
		hdr.Set(assistantwire.ConversationPinsHeader, "1") // The manager derives both pin capabilities from these routes.
	}
	if (r.Pattern == assistantwire.RouteHealthIntakeUI || r.Pattern == assistantwire.RouteHealthCatalogMedia) && p.Role == roleFull && p.Extension == "" {
		if owner, err := h.defaultOwnerOrErr(ctx); err == nil && owner == id {
			hdr.Set(assistantwire.HealthCatalogHeader, "1")
		}
	}
	set(assistantwire.DeviceNameHeader, p.Name)
	set(assistantwire.DeviceIDHeader, originDeviceID(ctx))
	if rc := requestClientOf(ctx); rc.Platform != "" {
		v := rc.Platform
		if rc.Version != "" {
			v += "/" + rc.Version
		}
		hdr.Set(assistantwire.ClientHeader, v)
	}
	if personSent(ctx) { // and whether a person's own app asks: what may change a held message (#10661)
		hdr.Set(assistantwire.PersonHeader, "1")
	}
	if admin {
		hdr.Set(assistantwire.AdminHeader, "1")
	}
	if p.Role == roleExtension {
		set(assistantwire.ExtensionHeader, p.Extension)
	}
	req := assistantwire.HTTPRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: relayQuery(r.URL.RawQuery), Header: hdr, Body: body}
	readReply := readsBusReply(w, r)
	// Check actual size too: an upload without a declared length may still go through http.request_streamed.
	// Body readers always get identity bytes, independently of the app's encoding negotiation.
	req.AcceptBodyGzip = !admin && !large && len(body) < bodyStreamMin && encodable(r) &&
		(readReply || acceptsClientGzip)
	req.ModeActor = modesActor(ctx)
	req.OwnerAnswer = devicewire.IsOwnerAnswer(ctx)
	req.ClarificationProof = clarificationRequestProof(ctx)
	req.HandoffApprover = handoffApproverOf(ctx) // only the resolve route's gate sets it (secret_handoff.go)
	req.SessionHandoff = assistantwire.SessionHandoffOf(ctx)
	if req.SessionHandoff == nil {
		req.Human = humanStartOf(ctx)
		req.ReplyInput = assistantwire.ReplyInputOf(ctx)
	}
	req.ShareTurnStartProof = shareTurnStartProofOf(ctx)
	req.SharePlanStartProof = sharePlanStartProofOf(ctx)
	if _, ok := ctx.Deadline(); !ok && !direct {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, relayHTTPTimeout(r.Pattern))
		defer cancel()
	}
	// Invalidate both sides of a write so readers cannot retain an in-flight result.
	changes := r.Method != http.MethodGet && r.Method != http.MethodHead
	if changes {
		h.inboxAnswers.changed(id)
	}
	var res assistantwire.HTTPResponse
	var bodyErr error
	if direct {
		err, bodyErr = h.relayUpload(ctx, caller, id, req, &res, w, r)
	} else {
		err = h.callBufferedHTTP(ctx, id, r.Pattern, req, legacy, &res)
	}
	if changes {
		h.inboxAnswers.changed(id)
	}
	if bodyErr != nil {
		writeBodyErr(w, bodyErr, bodyErr)
		return
	}
	if err != nil {
		writeOffline := func() {
			// Only delivery-aware forwarding distinguishes a dropped reply from non-dispatch.
			if op, ok := w.(*clientOpWriter); send && ok {
				op.managerNotDispatched = true
			}
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		}
		var coded *rpc.Error
		switch {
		case !send && errors.Is(r.Context().Err(), context.Canceled):
			// Only a caller cancel can mean 499. Sends retain their separate delivery states.
			w.WriteHeader(statusClientClosedRequest)
		case send && (errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, rpc.ErrNotSent)):
			writeOffline()
		case send && (errors.Is(err, errBusDropped) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)):
			body := errorBody(http.StatusBadGateway, assistantwire.CodeAssistantInDoubt, errSendInDoubt)
			body["error"] = i18n.Localize(errSendInDoubt, h.requestLang(r))
			body["delivered"], body["retryable"] = "unknown", false
			writeErrorBody(w, http.StatusBadGateway, body)
		case errors.Is(err, errBusOffline):
			writeOffline()
		case errors.As(err, &coded):
			writeErrCode(w, http.StatusBadGateway, coded.Code, err)
		default:
			writeErr(w, http.StatusBadGateway, err)
		}
		return
	}
	defer memtrim.AfterLarge(len(res.Body))
	res.Status = cmp.Or(res.Status, http.StatusOK)
	// Reject invalid manager statuses before any of its headers or body reach the client.
	if res.Status < http.StatusOK || res.Status > 599 {
		h.busSlog().Error(fmt.Sprintf("bus: [%s] http.request %s %s: answered HTTP status %d, the app gets 502", id, r.Method, loggedPath(r.URL.Path), res.Status),
			slog.String("event", "invalid_http_status"), slog.String("manager", id), slog.Int("status", res.Status))
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the manager answered HTTP status %d", res.Status))
		return
	}
	replyHeader := res.CanonicalHeader()
	res.Header = replyHeader
	if readReply || !acceptsClientGzip {
		if err := decodeBusReplyGzip(&res, replyHeader); err != nil {
			if capture, ok := w.(*bufferedWriter); ok {
				capture.busDecodeFailed = true
			}
			writeErr(w, http.StatusBadGateway, fmt.Errorf("decode manager gzip response: %w", err))
			return
		}
	}
	if err := h.acceptConversationDeletionReply(id, r, body, res); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if h.writeAssistantSearchReply(w, r, id, res) {
		return
	}
	w = h.relayConversationWriter(w, r, id)
	for name, v := range replyHeader {
		if !hopHeaders[name] {
			w.Header()[name] = v
		}
	}
	if signedURLOf(r.Context()) {
		w.Header().Set("Cache-Control", signedNoStoreHeader)
	}
	if res.Status >= http.StatusBadRequest && strings.HasPrefix(r.URL.Path, "/api/v1/machines/") && strings.HasSuffix(r.URL.Path, "/deploy") {
		res.Body = localizedDeploymentError(h.requestLang(r), res.Body)
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/inbox") || strings.HasPrefix(r.URL.Path, "/api/v1/translate") {
		if raw := inboxListRawOf(r); raw != nil && res.Status < http.StatusMultipleChoices {
			raw.kept = true // an inbox list: localized item by item as it is merged (inbox_forms.go)
		} else if localized := i18n.InboxJSON(h.requestLang(r), res.Body); !bytes.Equal(localized, res.Body) {
			res.Body = localized
			w.Header().Del("Content-Length")
		}
	}
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Body)
}

// relayConversationWriter applies deletion state only to the machine and session that answered.
func (h *Hub) relayConversationWriter(w http.ResponseWriter, r *http.Request, owner string) http.ResponseWriter {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/conversations/")
	if !ok {
		return w
	}
	mid, sid := r.PathValue("mid"), r.PathValue("sid")
	var machines []*Machine
	if mid != "" && sid != "" {
		machines = []*Machine{h.localMachine(mid)}
	} else {
		var child string
		sid, child, _ = strings.Cut(path, "/")
		if sid == "" || r.Method == http.MethodDelete && child == "" {
			return w
		}
		if r.Method == http.MethodGet && child == "delete-preview" {
			machines = []*Machine{h.localMachine(r.URL.Query().Get("machine_id"))}
		} else {
			machines = h.machinesNow()
		}
	}
	for _, m := range machines {
		if m != nil && h.machineOwner(m.cfg.ID) == owner {
			if _, known := m.session(sid); known {
				return conversationWriter(w, m, sid)
			}
		}
	}
	return w
}

// busBroadcast is ws.broadcast from a manager. Runs on the connection's read loop, so it must not block.
func (h *Hub) busBroadcast(c *busConn, params json.RawMessage) {
	h.busBroadcastContext(context.Background(), c, params)
}

func (h *Hub) busBroadcastContext(ctx context.Context, c *busConn, params json.RawMessage) {
	var p struct {
		Message json.RawMessage `json:"message"`
	}
	err := json.Unmarshal(params, &p)
	if err == nil {
		var typ string
		var data []byte
		typ, data, err = h.rewriteBusMessage(c, p.Message)
		if err == nil {
			c.broadcasts.EnqueueTraced(typ, bus.BroadcastCoalesceKey(typ, data), data, int64(len(data)), rpc.CallerTrace(ctx), string(rpc.CallerLineage(ctx)))
			return
		}
	}
	h.busSlog().Error("bus: ws.broadcast decode failed", slog.String("event", "broadcast_error"), slog.String("manager", c.ident.ID), slog.Any("reason", err))
}

func (h *Hub) drainBroadcasts(c *busConn) {
	ctx := context.WithoutCancel(c.ctx)
	from := c.managerID()
	for {
		item, ok := c.broadcasts.Next()
		if !ok {
			return
		}
		if h.bus.onBroadcastDeliver != nil {
			h.bus.onBroadcastDeliver()
		}
		if item.IsGap() {
			h.deliverBroadcastGap(ctx, from, item.Dropped(), item.InboxInvalidated(), item.HealthInvalidated())
			continue
		}
		done := hubhealth.StartBroadcastSpan(h.hubID(), from, item.Type(), item.Trace(), item.Lineage())
		h.deliverManagerBroadcast(ctx, from, managerBroadcast{typ: item.Type(), data: item.Data()})
		done()
	}
}

// Install progress is feature-gated and transient.
const (
	extensionOperationEvent    = "extension_operation"
	extensionOperationsFeature = "extension_operations"
)

func (h *Hub) toWanting(feature string, b []byte) {
	h.sendToFeature(feature, false, b)
}

func (h *Hub) sendToFeature(feature string, full bool, b []byte) {
	h.bus.audience.broadcast.Lock()
	defer h.bus.audience.broadcast.Unlock()
	h.mu.Lock()
	var targets []*client
	for c := range h.clients {
		if (!full || c.role == roleFull) && c.wants(feature) {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	forms := map[i18n.Lang][]byte{}
	legacy := map[i18n.Lang][]byte{}
	for _, c := range targets {
		c.queueFeature(feature, b, forms, legacy)
	}
}

func (c *client) queueFeature(feature string, b []byte, forms, legacy map[i18n.Lang][]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.urlFeatures[feature] && !c.meta.features[feature] {
		return // a hello withdrew the feature after recipient selection
	}
	var lang i18n.Lang
	if feature == extensionOperationsFeature {
		lang = c.frameLangLocked()
		b = localizedOnce(forms, lang, b, i18n.ExtensionEvent)
	}
	if !c.canonical() {
		if legacy[lang] == nil {
			legacy[lang] = compat.ProjectJSON(b, false)
		}
		b = legacy[lang]
	}
	c.queueProjected(b)
}

// localizedOnce shares immutable frames across recipients of the same language.
func localizedOnce(forms map[i18n.Lang][]byte, l i18n.Lang, b []byte, localize func(i18n.Lang, []byte) []byte) []byte {
	if form, ok := forms[l]; ok {
		return form
	}
	form := localize(l, b)
	forms[l] = form
	return form
}

func (h *Hub) toFullWanting(feature string, b []byte) {
	h.sendToFeature(feature, true, b)
}
