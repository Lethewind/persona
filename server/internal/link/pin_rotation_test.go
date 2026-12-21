package link

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestApplyPinAnnouncementGuards(t *testing.T) {
	dir1 := filepath.Join(t.TempDir(), "tls1")
	dir2 := filepath.Join(t.TempDir(), "tls2")
	dir3 := filepath.Join(t.TempDir(), "tls3")
	now := time.Now().UTC()
	_, fp1, err := LoadOrCreateHubTLS(dir1, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	_, fp2, err := LoadOrCreateHubTLS(dir2, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	_, fp3, err := LoadOrCreateHubTLS(dir3, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)

	// Prepare: active matches fp1, stages fp2.
	fp, fpNext, changed := ApplyPinAnnouncement(fp1, "", fp1, fp2)
	requireThat(t, changed && fp == fp1 && fpNext == fp2, "prepare got %q %q %v", fp, fpNext, changed)

	// Malformed non-empty fp_next must NOT wipe an already-staged valid fp_next.
	fp, fpNext, changed = ApplyPinAnnouncement(fp1, fp2, fp1, "not-a-valid-pin")
	requireThat(t, !changed && fp == fp1 && fpNext == fp2, "malformed next got %q %q %v", fp, fpNext, changed)

	// Commit: announced fp matches staged fp2 -> promotes fp=fp2, fp_next="".
	fp, fpNext, changed = ApplyPinAnnouncement(fp1, fp2, fp2, "")
	requireThat(t, changed && fp == fp2 && fpNext == "", "commit got %q %q %v", fp, fpNext, changed)

	// Abort: active matches fp1, announced fp_next="" clears staged fp2.
	fp, fpNext, changed = ApplyPinAnnouncement(fp1, fp2, fp1, "")
	requireThat(t, changed && fp == fp1 && fpNext == "", "abort got %q %q %v", fp, fpNext, changed)

	// Anti-MITM: unknown announced fp MUST be rejected without mutating pins.
	fp, fpNext, changed = ApplyPinAnnouncement(fp1, fp2, fp3, "")
	requireThat(t, !changed && fp == fp1 && fpNext == fp2, "unknown fp got %q %q %v", fp, fpNext, changed)

	// N-1 hub omits both fp and fp_next -> preserves current pins safely.
	fp, fpNext, changed = ApplyPinAnnouncement(fp1, fp2, "", "")
	requireThat(t, !changed && fp == fp1 && fpNext == fp2, "n-1 got %q %q %v", fp, fpNext, changed)
}

func TestParsePairLinkWithFPNextAndViaFPNext(t *testing.T) {
	dir1 := filepath.Join(t.TempDir(), "tls1")
	dir2 := filepath.Join(t.TempDir(), "tls2")
	dir3 := filepath.Join(t.TempDir(), "tls3")
	dir4 := filepath.Join(t.TempDir(), "tls4")
	now := time.Now().UTC()
	_, fp1, err := LoadOrCreateHubTLS(dir1, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	_, fp2, err := LoadOrCreateHubTLS(dir2, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	_, viaFP1, err := LoadOrCreateHubTLS(dir3, []string{"member.persona.invalid"}, now)
	requireNoError(t, err)
	_, viaFP2, err := LoadOrCreateHubTLS(dir4, []string{"member.persona.invalid"}, now)
	requireNoError(t, err)

	q := url.Values{
		"url":         {"http://192.0.2.10:18660"},
		"token":       {"jp_rot"},
		"hub":         {"hub-1"},
		"fp":          {fp1},
		"fp_next":     {fp2},
		"tls":         {"18662"},
		"machine":     {"laptop"},
		"via":         {"https://203.0.113.1:18662", "https://member.example.com"},
		"via_fp":      {viaFP1, ""},
		"via_fp_next": {viaFP2, ""},
	}
	_, cfg, err := parsePairLink("persona://link?" + q.Encode())
	requireNoError(t, err)
	requireEqual(t, cfg.FP, fp1)
	requireEqual(t, cfg.FPNext, fp2)
	requireEqual(t, len(cfg.Via), 2)
	requireEqual(t, cfg.Via[0].FP, viaFP1)
	requireEqual(t, cfg.Via[0].FPNext, viaFP2)
	requireEqual(t, cfg.Via[1].FP, "")
	requireEqual(t, cfg.Via[1].FPNext, "")

	// Duplicate or malformed fp_next is ignored.
	q.Set("fp_next", fp1)
	_, cfgDup, err := parsePairLink("persona://link?" + q.Encode())
	requireNoError(t, err)
	requireEqual(t, cfgDup.FPNext, "")

	q.Set("fp_next", "bad-pin")
	_, cfgBad, err := parsePairLink("persona://link?" + q.Encode())
	requireNoError(t, err)
	requireEqual(t, cfgBad.FPNext, "")
}

func TestLinkZeroDisconnectDualKeyRotationAndOfflineSoak(t *testing.T) {
	now := time.Now().UTC()
	cert1, fp1, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls1"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	cert2, fp2, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls2"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	_, fpUnknown, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls3"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)

	var certMu sync.RWMutex
	activeCert := &cert1
	setActiveCert := func(c *tls.Certificate) {
		certMu.Lock()
		activeCert = c
		certMu.Unlock()
	}

	var controlConns atomic.Int32
	helloSeen := make(chan struct{}, 4)
	streamOpened := make(chan string, 4)
	wsClosed := make(chan struct{}, 4)
	var subsMu sync.Mutex
	var subs []chan Message
	broadcast := func(msg Message) {
		subsMu.Lock()
		defer subsMu.Unlock()
		for _, ch := range subs {
			ch <- msg
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc(Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jd_rot" {
			http.Error(w, "unauth", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ch := make(chan Message, 8)
		subsMu.Lock()
		subs = append(subs, ch)
		subsMu.Unlock()
		defer func() {
			_ = c.CloseNow()
			select {
			case wsClosed <- struct{}{}:
			default:
			}
		}()
		var hello Message
		if _, b, err := c.Read(r.Context()); err != nil || json.Unmarshal(b, &hello) != nil || hello.Type != "hello" {
			return
		}
		controlConns.Add(1)
		helloSeen <- struct{}{}
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				b, _ := json.Marshal(msg)
				if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
					return
				}
			}
		}
	})
	mux.HandleFunc(StreamPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jd_rot" {
			http.Error(w, "unauth", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		streamOpened <- r.URL.Query().Get("id")
		// Wait briefly for client close or request cancellation.
		_, _, _ = c.Read(r.Context())
	})

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			certMu.RLock()
			defer certMu.RUnlock()
			return activeCert, nil
		},
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	hubURL := "https://" + rawLn.Addr().String()

	sockDir, err := os.MkdirTemp("", "plnk")
	requireNoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	nodeSock := filepath.Join(sockDir, "n.sock")
	nodeLn, err := net.Listen("unix", nodeSock)
	requireNoError(t, err)
	t.Cleanup(func() { _ = nodeLn.Close() })
	go func() {
		for {
			conn, aErr := nodeLn.Accept()
			if aErr != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				buf := make([]byte, 64)
				for {
					if _, rErr := nc.Read(buf); rErr != nil {
						return
					}
				}
			}(conn)
		}
	}()

	// Start client pinned to fp1.
	cfgPath := newConfigPath(t)
	saveTestConfig(t, cfgPath, Config{
		Machine:   "laptop",
		Hub:       "hub-1",
		FP:        fp1,
		Token:     "jd_rot",
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})
	statusCh, _ := runLink(t, Options{
		Path:        cfgPath,
		Target:      nodeSock,
		PingEvery:   time.Second,
		PingTimeout: 2 * time.Second,
	})
	waitFor(t, statusCh, func(s Status) bool { return s.State == "connected" })
	receiveWithin(t, helloSeen, 5*time.Second, "hub did not receive initial hello")
	requireEqual(t, controlConns.Load(), int32(1))

	// Stage 1 (Prepare): hub announces fp=fp1, fp_next=fp2 over existing control WS.
	broadcast(Message{
		Type:      "endpoints",
		FP:        fp1,
		FPNext:    fp2,
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})
	eventually(t, func() bool {
		c, err := Load(cfgPath)
		return err == nil && c.FP == fp1 && c.FPNext == fp2
	})

	// Anti-MITM check: forged unknown fp announcement must be ignored.
	broadcast(Message{
		Type:      "endpoints",
		FP:        fpUnknown,
		FPNext:    "",
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})

	// Stage 2 (Commit): hot-swap server TLS cert to cert2 WITHOUT closing the active control WS,
	// then announce fp=fp2, fp_next="".
	setActiveCert(&cert2)
	broadcast(Message{
		Type:      "endpoints",
		FP:        fp2,
		FPNext:    "",
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})
	eventually(t, func() bool {
		c, err := Load(cfgPath)
		return err == nil && c.FP == fp2 && c.FPNext == ""
	})

	// Control WS was NEVER disconnected (still connection #1), and a NEW stream dialed against cert2 succeeds!
	requireEqual(t, controlConns.Load(), int32(1))
	requireOpen(t, wsClosed, "active control WebSocket was disconnected during TLS commit")
	broadcast(Message{Type: "open", ID: "stream-after-commit"})
	gotStream := receiveWithin(t, streamOpened, 5*time.Second, "new stream failed after TLS commit")
	requireEqual(t, gotStream, "stream-after-commit")
	requireEqual(t, controlConns.Load(), int32(1))

	// Stage 3 (Offline soak client): a second client soaked with {fp1, fp2} dials AFTER commit when server serves cert2.
	offlinePath := newConfigPath(t)
	saveTestConfig(t, offlinePath, Config{
		Machine:   "laptop",
		Hub:       "hub-1",
		FP:        fp1,
		FPNext:    fp2,
		Token:     "jd_rot",
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})
	offlineStatus, _ := runLink(t, Options{
		Path:        offlinePath,
		PingEvery:   time.Second,
		PingTimeout: 2 * time.Second,
	})
	waitFor(t, offlineStatus, func(s Status) bool { return s.State == "connected" })
	receiveWithin(t, helloSeen, 5*time.Second, "hub did not receive offline-soak hello")
	broadcast(Message{
		Type:      "endpoints",
		FP:        fp2,
		FPNext:    "",
		Endpoints: []Endpoint{{URL: hubURL, Kind: "lan"}},
	})
	eventually(t, func() bool {
		c, err := Load(offlinePath)
		return err == nil && c.FP == fp2 && c.FPNext == ""
	})

	// Stage 4 (Un-soaked client): a client pinned ONLY to retired fp1 must fail TLS verification against cert2.
	resp, err := Pinned(fp1).Get(hubURL + Path)
	if err == nil {
		resp.Body.Close()
		t.Fatal("client pinned only to retired fp1 connected to cert2")
	}
}

func TestEntryHubZeroDisconnectDualKeyRotation(t *testing.T) {
	now := time.Now().UTC()
	hubCert, hubFP, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "hub"), []string{"hub-1.persona.invalid"}, now)
	requireNoError(t, err)
	entryCert1, entryFP1, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "entry1"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	entryCert2, entryFP2, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "entry2"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)

	// Center Hub behind the Entry Hub (not directly reachable except through Entry Hub's CONNECT tunnel).
	streamOpened := make(chan string, 4)
	helloSeen := make(chan struct{}, 4)
	pushMsg := make(chan Message, 8)
	var controlConns atomic.Int32

	hubMux := http.NewServeMux()
	hubMux.HandleFunc(Path, func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var hello Message
		if _, b, err := c.Read(r.Context()); err != nil || json.Unmarshal(b, &hello) != nil || hello.Type != "hello" {
			return
		}
		controlConns.Add(1)
		helloSeen <- struct{}{}
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-pushMsg:
				b, _ := json.Marshal(msg)
				if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
					return
				}
			}
		}
	})
	hubMux.HandleFunc(StreamPath, func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		streamOpened <- r.URL.Query().Get("id")
		_, _, _ = c.Read(r.Context())
	})
	hubRawLn, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	hubTLS := tls.NewListener(hubRawLn, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{hubCert}})
	hubSrv := &http.Server{Handler: hubMux}
	go func() { _ = hubSrv.Serve(hubTLS) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hubSrv.Shutdown(ctx)
	})
	_, hubPort, _ := net.SplitHostPort(hubRawLn.Addr().String())
	tunnelTarget := "hub-1.persona.invalid:" + hubPort
	tunnelURL := "https://" + tunnelTarget

	// Entry Hub with hot-swappable outer TLS certificate.
	var entryMu sync.RWMutex
	activeEntryCert := &entryCert1
	entryRawLn, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	entryTLS := tls.NewListener(entryRawLn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			entryMu.RLock()
			defer entryMu.RUnlock()
			return activeEntryCert, nil
		},
	})
	entrySrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != tunnelTarget {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		up, err := net.Dial("tcp", hubRawLn.Addr().String())
		if err != nil {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = up.Close()
			return
		}
		clientConn, brw, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = brw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = brw.Flush()
		go func() { defer up.Close(); defer clientConn.Close(); _, _ = io.Copy(up, brw) }()
		go func() { defer up.Close(); defer clientConn.Close(); _, _ = io.Copy(clientConn, up) }()
	})}
	go func() { _ = entrySrv.Serve(entryTLS) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = entrySrv.Shutdown(ctx)
	})
	entryURL := "https://" + entryRawLn.Addr().String()

	sockDir, err := os.MkdirTemp("", "plnk-ent")
	requireNoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	nodeSock := filepath.Join(sockDir, "n.sock")
	nodeLn, err := net.Listen("unix", nodeSock)
	requireNoError(t, err)
	t.Cleanup(func() { _ = nodeLn.Close() })
	go func() {
		for {
			nc, aErr := nodeLn.Accept()
			if aErr != nil {
				return
			}
			go func(conn net.Conn) { defer conn.Close(); _, _ = io.Copy(io.Discard, conn) }(nc)
		}
	}()

	cfgPath := newConfigPath(t)
	saveTestConfig(t, cfgPath, Config{
		Machine:   "laptop",
		Hub:       "hub-1",
		FP:        hubFP,
		Token:     "jd_ent",
		Endpoints: []Endpoint{{URL: tunnelURL, Kind: "name"}},
		Via:       []Entry{{URL: entryURL, FP: entryFP1}},
	})
	statusCh, _ := runLink(t, Options{
		Path:        cfgPath,
		Target:      nodeSock,
		PingEvery:   time.Second,
		PingTimeout: 2 * time.Second,
	})
	waitFor(t, statusCh, func(s Status) bool { return s.State == "connected" && s.Kind == KindEntry })
	receiveWithin(t, helloSeen, 5*time.Second, "hub did not receive hello through entry hub")

	// Prepare outer Entry Hub rotation: center pushes Via with entryFPNext=entryFP2.
	viaPrepared := []Entry{{URL: entryURL, FP: entryFP1, FPNext: entryFP2}}
	pushMsg <- Message{Type: "endpoints", FP: hubFP, Endpoints: []Endpoint{{URL: tunnelURL, Kind: "name"}}, Via: &viaPrepared}
	eventually(t, func() bool {
		c, err := Load(cfgPath)
		return err == nil && len(c.Via) == 1 && c.Via[0].FP == entryFP1 && c.Via[0].FPNext == entryFP2
	})

	// Commit outer Entry Hub rotation WITHOUT disconnecting existing control WS:
	entryMu.Lock()
	activeEntryCert = &entryCert2
	entryMu.Unlock()
	viaCommitted := []Entry{{URL: entryURL, FP: entryFP2}}
	pushMsg <- Message{Type: "endpoints", FP: hubFP, Endpoints: []Endpoint{{URL: tunnelURL, Kind: "name"}}, Via: &viaCommitted}
	eventually(t, func() bool {
		c, err := Load(cfgPath)
		return err == nil && len(c.Via) == 1 && c.Via[0].FP == entryFP2 && c.Via[0].FPNext == ""
	})

	// Open a NEW stream through the rotated Entry Hub (must succeed against entryCert2 without dropping control WS!).
	pushMsg <- Message{Type: "open", ID: "stream-after-entry-rotate"}
	gotStream := receiveWithin(t, streamOpened, 5*time.Second, "stream through rotated entry hub failed")
	requireEqual(t, gotStream, "stream-after-entry-rotate")
	requireEqual(t, controlConns.Load(), int32(1))
}
