package devices

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/proxy"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	kindService, errConnectorInvalid = "service", "连接器已经配对给了别的 Persona 服务器，原来的凭据失效：在管理界面重新配对这台电脑"
	connectorDialTimeout             = 10 * time.Second
)

var (
	serviceProbeEvery, connectorRefusedWait = 30 * time.Second, 5 * time.Minute
	errConnectorPin                         = errors.New("TLS 公钥指纹和配对时的不一样：那里不是这台电脑的连接器")
)

type (
	serviceState struct {
		probed, wait           time.Time
		ok, invalid, attention bool
		rtt, pairGen           int
		err, version, attRev   string
		probeSeq, appliedSeq   uint64
		cred                   *connectorCred
	}
	connectorCred      struct{ fp, token string }
	connectorHTTPError struct {
		retry time.Duration
		msg   string
	}
	svcReader func([]byte) (int, error)
)

func (e *connectorHTTPError) Error() string                            { return e.msg }
func (f svcReader) Read(p []byte) (int, error)                         { return f(p) }
func clip(s string, n int) string                                      { return textfmt.Clip(s, n) }
func (m *Machine) svcMovedOnLocked(gen int) bool                       { return m.svc.invalid || m.svc.pairGen != gen }
func noSvcRedirect(*http.Request, []*http.Request) error               { return http.ErrUseLastResponse }
func (d *Devices) linkPingTimes() (time.Duration, time.Duration, bool) { return linkPing(d.config()) }
func connectorClient(tr *http.Transport) *http.Client {
	return &http.Client{Transport: tr, Timeout: 2 * connectorDialTimeout, CheckRedirect: noSvcRedirect}
}
func (m *Machine) connectorCred(ctx context.Context) (*connectorCred, int, error) {
	if m.d != nil && m.d.isMachineRevoked(m) {
		return nil, 0, errMachineRevoked
	}
	m.mu.Lock()
	cached, gen := m.svc.cred, m.svc.pairGen
	m.mu.Unlock()
	if cached != nil {
		return cached, gen, nil
	}
	c, err := buswire.Call(ctx, m.d.opts.Hub, devicewire.ConnectorCredMethod, devicewire.ConnectorCredRequest{MachineID: m.cfg.ID})
	if err != nil {
		return nil, 0, err
	}
	if c.Token == "" {
		return nil, 0, errors.New("这台电脑的连接器还没配对：在管理界面这台电脑上点「重新配对」，粘贴它的 persona://connector 链接")
	}
	cred := &connectorCred{fp: c.FP, token: c.Token}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.d != nil && m.d.isRevoked(wireids.MachineID(m.cfg.ID), devicewire.NodeUID(m.uid)) {
		return nil, 0, errMachineRevoked
	}
	if m.svc.invalid {
		return nil, 0, errors.New(errConnectorInvalid)
	}
	if m.svc.cred != nil {
		return m.svc.cred, m.svc.pairGen, nil
	}
	if m.svc.pairGen != gen {
		return nil, 0, errors.New("这台电脑的连接器刚重新配对，稍后再试")
	}
	m.svc.cred = cred
	return cred, gen, nil
}
func connectorTransport(fp, proxyURL string) (*http.Transport, error) {
	base := &net.Dialer{Timeout: connectorDialTimeout, KeepAlive: 30 * time.Second}
	dial := base.DialContext
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		addr, aerr := netproxy.DialAddress(u)
		if err != nil || aerr != nil || u.Port() == "" || u.Scheme != "socks5" && u.Scheme != "socks5h" {
			return nil, errors.New("proxy 要写成 socks5://主机:端口")
		}
		var auth *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		d, err := proxy.SOCKS5("tcp", addr, auth, base)
		if err != nil {
			return nil, err
		}
		dial = d.(proxy.ContextDialer).DialContext
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || link.Pin(cs.PeerCertificates[0]) != fp {
				return errConnectorPin
			}
			return nil
		}}
	return &http.Transport{ResponseHeaderTimeout: connectorDialTimeout, MaxIdleConns: 1, IdleConnTimeout: time.Minute,
		DialTLSContext: func(ctx context.Context, netw, addr string) (net.Conn, error) {
			raw, err := dial(ctx, netw, addr)
			if err != nil {
				return nil, err
			}
			c := tls.Client(raw, tlsCfg)
			if err := c.HandshakeContext(ctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			return c, nil
		}}, nil
}
func connectorError(resp *http.Response) *connectorHTTPError {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	var e struct{ Error, Message string }
	_ = json.Unmarshal(b, &e)
	msg := textfmt.OneLine(e.Message)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return &connectorHTTPError{retry: retryAfterOf(resp), msg: "连接器那边试错太多次，暂时拒绝：稍后再试"}
	case resp.StatusCode == http.StatusUnauthorized:
		return &connectorHTTPError{retry: connectorRefusedWait, msg: "连接器不认这台 Persona 服务器的凭据：重新配对"}
	case e.Error == "node_unavailable" && strings.HasPrefix(msg, link.NodeDownSelf+link.NodeDownMarker):
		return &connectorHTTPError{msg: clip("这台电脑的"+strings.TrimPrefix(msg, link.NodeDownSelf), 200)}
	case e.Error == "node_unavailable" && strings.Contains(msg, link.NodeDownMarker):
		return &connectorHTTPError{msg: clip(msg, 200)}
	case e.Error == "node_unavailable" && msg != "":
		return &connectorHTTPError{msg: "这台电脑的" + link.NodeDownMarker + "：" + clip(msg, 200)}
	case e.Error == "node_unavailable":
		return &connectorHTTPError{msg: "这台电脑的" + link.NodeDownMarker}
	case msg != "":
		return &connectorHTTPError{msg: clip(msg, 200)}
	}
	return &connectorHTTPError{msg: "连接器回了 " + resp.Status}
}
func retryAfterOf(resp *http.Response) time.Duration {
	if n, err := strconv.ParseUint(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64); err == nil && n > 0 {
		if n > math.MaxInt64/uint64(time.Second) {
			return time.Hour
		}
		return time.Duration(n) * time.Second
	}
	return time.Minute
}
func (m *Machine) dialService(ctx context.Context) (*nodePipe, error) {
	if m.d != nil && m.d.isMachineRevoked(m) {
		return nil, errMachineRevoked
	}
	m.mu.Lock()
	st := m.svc
	m.mu.Unlock()
	if st.invalid {
		return nil, errors.New(errConnectorInvalid)
	}
	if time.Now().Before(st.wait) {
		rem := time.Until(st.wait).Round(time.Second)
		if st.err != "" {
			return nil, fmt.Errorf("%s（%s 后再试）", st.err, rem)
		}
		return nil, fmt.Errorf("连接器暂时拒绝，%s 后再试", rem)
	}
	if m.cfg.Address == "" {
		return nil, errors.New("hub.json 里这台没有 address（连接器的 主机:端口）")
	}
	cred, gen, err := m.connectorCred(ctx)
	if err != nil {
		return nil, err
	}
	tr, err := connectorTransport(cred.fp, m.cfg.Proxy)
	if err != nil {
		return nil, err
	}
	every, timeout, set := m.d.linkPingTimes()
	hdr := http.Header{"Authorization": {"Bearer " + cred.token}}
	if set {
		hdr.Set(link.PingHeader, link.PingHeaderValue(every, timeout))
	}
	dctx, cancel := context.WithTimeout(ctx, 2*connectorDialTimeout)
	conn, resp, err := websocket.Dial(dctx, "wss://"+m.cfg.Address+link.ConnectorStreamPath, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: tr, CheckRedirect: noSvcRedirect}, HTTPHeader: hdr, CompressionMode: link.StreamCompression,
	})
	cancel()
	if err != nil {
		tr.CloseIdleConnections()
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			herr := connectorError(resp)
			m.refused(gen, resp.StatusCode, herr, true)
			return nil, herr
		}
		return nil, err
	}
	conn.SetReadLimit(64 << 20)
	sctx, scancel := context.WithCancelCause(context.Background())
	nc := websocket.NetConn(sctx, conn, websocket.MessageBinary)
	go func() {
		if err := connectorKeepalive(sctx, every, timeout, conn.Ping); err != nil {
			scancel(err)
			_ = conn.CloseNow()
		}
	}()
	var revoked atomic.Bool
	return &nodePipe{
		r: svcReader(func(p []byte) (int, error) {
			n, err := nc.Read(p)
			if err != nil && websocket.CloseStatus(err) == link.CloseRevoked && revoked.CompareAndSwap(false, true) {
				m.serviceInvalidated(gen)
			}
			return n, err
		}),
		w: nc,
		lastErr: func() string {
			if revoked.Load() {
				m.mu.Lock()
				same := m.svc.pairGen == gen
				m.mu.Unlock()
				if same {
					return errConnectorInvalid
				}
			}
			if c := context.Cause(sctx); c != nil && !errors.Is(c, context.Canceled) {
				return c.Error()
			}
			return ""
		},
		close: sync.OnceFunc(func() { scancel(nil); _ = nc.Close(); tr.CloseIdleConnections() }),
	}, nil
}
func connectorKeepalive(ctx context.Context, every, timeout time.Duration, ping func(context.Context) error) error {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, timeout)
			err := ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("connector: no pong within %s: %w", timeout, err)
			}
		}
	}
}
func (m *Machine) refused(gen, status int, herr *connectorHTTPError, withErr bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svcMovedOnLocked(gen) {
		return
	}
	m.svc.applyRefusal(status, herr)
	if withErr && herr.retry > 0 {
		m.svc.err = herr.Error()
	}
}
func (s *serviceState) applyRefusal(status int, herr *connectorHTTPError) {
	if status == http.StatusUnauthorized {
		s.cred = nil
	}
	if herr.retry > 0 {
		s.wait = time.Now().Add(herr.retry)
	}
}
func (m *Machine) serviceInvalidated(gen int) {
	m.mu.Lock()
	if m.svcMovedOnLocked(gen) {
		m.mu.Unlock()
		return
	}
	m.svc.invalid, m.svc.ok, m.svc.err, m.svc.cred = true, false, errConnectorInvalid, nil
	m.mu.Unlock()
	m.d.logf("[%s] connector: credential revoked (paired with another hub)", m.cfg.ID)
	m.d.changed()
}
func (m *Machine) serviceReachable() (bool, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.svc; st.invalid || time.Now().Before(st.wait) || !st.probed.IsZero() && !st.ok {
		return false, 0
	}
	return true, m.svc.rtt
}
func (m *Machine) serviceWhy() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc.err != "" || !time.Now().Before(m.svc.wait) {
		return m.svc.err
	}
	return "连接器暂时拒绝，稍后再试"
}
func (m *Machine) probeService(ctx context.Context) {
	if m.d != nil && m.d.isMachineRevoked(m) {
		return
	}
	m.mu.Lock()
	if m.svc.invalid || time.Now().Before(m.svc.wait) || m.cfg.Address == "" {
		m.mu.Unlock()
		return
	}
	m.svc.probeSeq++
	seq, gen := m.svc.probeSeq, m.svc.pairGen
	m.mu.Unlock()
	var info link.ConnectorInfo
	var rtt, status int
	var refusal *connectorHTTPError
	errStr := func() string {
		cred, credGen, err := m.connectorCred(ctx)
		if err != nil {
			return err.Error()
		}
		if credGen != gen {
			m.mu.Lock()
			m.svc.probeSeq++
			seq, gen = m.svc.probeSeq, credGen
			m.mu.Unlock()
		}
		tr, err := connectorTransport(cred.fp, m.cfg.Proxy)
		if err != nil {
			return err.Error()
		}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+m.cfg.Address+link.ConnectorInfoPath, nil)
		if err != nil {
			return "连接器的地址不对：" + err.Error()
		}
		req.Header.Set("Authorization", "Bearer "+cred.token)
		req.Header.Set(link.MachineNameHeader, url.QueryEscape(m.name()))
		t0 := time.Now()
		resp, err := connectorClient(tr).Do(req)
		if err != nil {
			return "连不上连接器：" + err.Error()
		}
		defer resp.Body.Close()
		rtt = clampRTT(max(1, time.Since(t0).Milliseconds()))
		if resp.StatusCode != http.StatusOK {
			status, refusal = resp.StatusCode, connectorError(resp)
			return refusal.Error()
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&info); err != nil {
			info.Version = ""
			return "连接器的回答看不懂：" + err.Error()
		}
		if info.Machine != "" && info.Machine != m.cfg.ID {
			return fmt.Sprintf("那里的连接器配对的是 %q，不是这台", clip(textfmt.OneLine(info.Machine), 64))
		}
		return ""
	}()
	ok := errStr == ""
	if !ok {
		rtt = 0
	}
	m.mu.Lock()
	if m.svcMovedOnLocked(gen) || seq < m.svc.appliedSeq {
		m.mu.Unlock()
		return
	}
	was := m.svc.ok
	if refusal != nil {
		m.svc.applyRefusal(status, refusal)
	}
	m.svc.appliedSeq, m.svc.probed, m.svc.ok, m.svc.rtt, m.svc.err = seq, time.Now(), ok, rtt, errStr
	m.svc.version = cmp.Or(info.Version, m.svc.version)
	if ok {
		m.svc.attention, m.svc.attRev = slices.Contains(info.Features, link.FeatureAttention), info.AttentionRev
	}
	m.mu.Unlock()
	if was != ok {
		m.d.changed()
		m.wake()
		if ok {
			m.d.logf("[%s] connector answers (%d ms)", m.cfg.ID, rtt)
		} else {
			m.d.logf("[%s] connector: %s", m.cfg.ID, errStr)
		}
	}
	if ok {
		m.wakeAttention()
	}
}
func (d *Devices) probeServices(ctx context.Context) {
	for {
		for _, m := range d.cfgMachines() {
			if m.cfg.Kind == kindService && m.dialNode == nil {
				pctx, cancel := context.WithTimeout(ctx, 2*connectorDialTimeout)
				m.probeService(pctx)
				cancel()
			}
		}
		if !sleepCtx(ctx, serviceProbeEvery) {
			return
		}
	}
}
func validHostPort(a string) bool {
	h, p, err := net.SplitHostPort(a)
	return !strings.Contains(a, "/") && err == nil && h != "" && link.ValidPort(p)
}
func (d *Devices) PairConnector(ctx context.Context, p devicewire.PairConnector) (string, string, error) {
	if d.isRevoked(wireids.MachineID(p.MachineID), d.uidOfMachine(p.MachineID)) {
		return "", "", errMachineRevoked
	}
	addrs, fp, code, err := link.ParseConnectorLink(p.Link)
	if err != nil {
		return "", "", err
	}
	if address := strings.TrimSpace(p.Address); address != "" {
		if !validHostPort(address) {
			return "", "", errors.New("地址写成 主机:端口（IPv6 带方括号）")
		}
		addrs = []string{address}
	}
	if len(addrs) == 0 {
		return "", "", errors.New("配对链接里没有地址：填上那台电脑的 主机:端口")
	}
	tr, err := connectorTransport(fp, p.Proxy)
	if err != nil {
		return "", "", err
	}
	defer tr.CloseIdleConnections()
	client, cfg, token := connectorClient(tr), d.config(), "jc_"+randomHex(32)
	body, _ := json.Marshal(map[string]string{"code": code, "token": token, "machine": p.MachineID,
		"hub_id": cfg.HubID, "hub_name": cfg.HubName, "machine_name": cmp.Or(entryNames(cfg)[p.MachineID], p.MachineID)})
	var errs []string
	for _, a := range addrs {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+a+link.ConnectorPairPath, bytes.NewReader(body))
		if err != nil {
			errs = append(errs, a+"：地址不对："+err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if errors.Is(err, errConnectorPin) {
			return "", "", errConnectorPin
		} else if err != nil {
			errs = append(errs, a+"："+err.Error())
			continue
		}
		if resp.StatusCode != http.StatusOK {
			herr := connectorError(resp)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized {
				return "", "", errors.New("配对码不对、用过了或过期了：在那台电脑上重新生成")
			}
			return "", "", herr
		}
		var out struct{ Version string }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out)
		_ = resp.Body.Close()
		if _, err := buswire.Call(ctx, d.opts.Hub, devicewire.ConnectorPairedMethod, devicewire.ConnectorCred{
			MachineID: p.MachineID, FP: fp, Token: token, Version: clip(textfmt.OneLine(out.Version), 80),
		}); err != nil {
			return "", "", err
		}
		if m := d.cfgMachine(p.MachineID); m != nil {
			m.mu.Lock()
			m.svc = serviceState{version: out.Version, pairGen: m.svc.pairGen + 1, cred: &connectorCred{fp: fp, token: token}}
			m.mu.Unlock()
			m.wake()
		}
		d.logf("[%s] connector paired at %s", p.MachineID, a)
		return a, out.Version, nil
	}
	return "", "", errors.New("连不上那台电脑的连接器：" + strings.Join(errs, "；"))
}
func linkPing(cfg devicewire.Config) (time.Duration, time.Duration, bool) {
	if every, timeout, ok := link.PingTimesMS(int64(cfg.LinkPingMS), int64(cfg.LinkPingTimeoutMS)); ok {
		return every, timeout, true
	}
	return link.PingEvery, link.PingTimeout, false
}
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
