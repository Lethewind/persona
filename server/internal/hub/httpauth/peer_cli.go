package httpauth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hub/peercount"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// PeerCLIUsage is `personad hub peer`'s usage line.
const PeerCLIUsage = "usage: personad hub peer add <code>|- | list | remove <hub_id> | center [<hub_id>] [--confirm]"

type loopbackCallErr struct {
	status int
	code   string
	text   string
}

func (e *loopbackCallErr) Error() string { return e.text }
func (e *loopbackCallErr) Status() int   { return e.status }
func (e *loopbackCallErr) Code() string  { return e.code }

// PeerHelpAsked reports whether args request help for `hub peer`.
func PeerHelpAsked(args []string) bool {
	if len(args) > 0 && args[0] == "help" {
		return true
	}
	return slices.ContainsFunc(args, clitext.IsHelpArg)
}

// CheckPeerArgs validates `personad hub peer` arguments before reading hub.json.
func CheckPeerArgs(args []string) error {
	if len(args) == 0 {
		return clitext.UsageError(PeerCLIUsage)
	}
	rest := args[1:]
	switch args[0] {
	case "add":
		if len(rest) != 1 || (rest[0] != "-" && strings.HasPrefix(rest[0], "-")) {
			return clitext.UsageError("usage: personad hub peer add <code> (- reads the code from stdin)")
		}
	case "list":
		if len(rest) != 0 {
			return clitext.UsageError("usage: personad hub peer list (takes no arguments)")
		}
	case "remove":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			return clitext.UsageError("usage: personad hub peer remove <hub_id>")
		}
	case "center":
		ids := 0
		for _, a := range rest {
			switch {
			case a == "--confirm":
			case strings.HasPrefix(a, "-"):
				return clitext.UsageError(fmt.Sprintf("peer center: unknown flag %q; usage: personad hub peer center [<hub_id>] [--confirm]", a))
			default:
				ids++
			}
		}
		if ids > 1 {
			return clitext.UsageError("usage: personad hub peer center [<hub_id>] [--confirm] (at most one hub id)")
		}
	default:
		return clitext.UsageError(fmt.Sprintf("unknown peer command %q; %s", args[0], PeerCLIUsage))
	}
	return nil
}

// ReadPeerCode reads one pairing code line from stdin while respecting ctx cancellation.
func ReadPeerCode(ctx context.Context, l i18n.Lang, stdin io.Reader) (string, error) {
	type read struct {
		line string
		err  error
	}
	got := make(chan read, 1)
	go func() {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		got <- read{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-got:
		if r.err != nil && r.line == "" {
			return "", &cliError{i18n.T(l, "hub-cli.code_unreadable", i18n.Args{"error": r.err}), r.err}
		}
		return strings.TrimSpace(r.line), nil
	}
}

var peerCLIStates = map[string]string{
	"connected":  "hub-cli.state_connected",
	"connecting": "hub-cli.state_connecting",
	"offline":    "hub-cli.state_offline",
	"refused":    "hub-cli.state_refused",
}

func formatPeerState(l i18n.Lang, state string, rttMS *int, errMsg string) string {
	s := clitext.Inert(state)
	if key := peerCLIStates[state]; key != "" {
		s = i18n.T(l, key)
	}
	if rttMS != nil {
		s += i18n.T(l, "hub-cli.state_rtt", i18n.Args{"ms": *rttMS})
	}
	if errMsg != "" {
		s += i18n.T(l, "hub-cli.state_error", i18n.Args{"error": clitext.Inert(errMsg)})
	}
	return s
}

// RunPeerCommand executes `personad hub peer ...` against a caller-supplied loopback adminCall function.
func RunPeerCommand(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	out io.Writer,
	call func(ctx context.Context, method, path string, body, out any) error,
) error {
	l := i18n.Terminal()
	switch args[0] {
	case "add":
		code := args[1]
		var err error
		if code == "-" {
			if code, err = ReadPeerCode(ctx, l, stdin); err != nil {
				return err
			}
		}
		var p struct {
			HubID string `json:"hub_id"`
			Name  string `json:"name"`
			State string `json:"state"`
			RTTMS *int   `json:"rtt_ms,omitempty"`
			Error string `json:"error,omitempty"`
		}
		if err := call(ctx, http.MethodPost, "/api/v1/admin/cli/peers", map[string]string{"code": code}, &p); err != nil {
			return err
		}
		fmt.Fprintln(out, i18n.T(l, "hub-cli.peer_added", i18n.Args{
			"name":  clitext.Inert(p.Name),
			"id":    clitext.Inert(p.HubID),
			"state": formatPeerState(l, p.State, p.RTTMS, p.Error),
		}))
		return nil
	case "list":
		var res struct {
			Peers []struct {
				HubID           string `json:"hub_id"`
				Name            string `json:"name"`
				State           string `json:"state"`
				RTTMS           *int   `json:"rtt_ms,omitempty"`
				Error           string `json:"error,omitempty"`
				Machines        int    `json:"machines"`
				MachinesRelayed int    `json:"machines_relayed,omitempty"`
				MachinesDirect  int    `json:"machines_direct,omitempty"`
				Role            string `json:"role"`
			} `json:"peers"`
			Discovered []struct {
				HubID     string   `json:"hub_id"`
				Name      string   `json:"name"`
				Addresses []string `json:"addresses"`
			} `json:"discovered"`
		}
		if err := call(ctx, http.MethodGet, "/api/v1/admin/cli/peers", nil, &res); err != nil {
			return err
		}
		var mesh struct {
			Role   string `json:"role"`
			Term   int64  `json:"term"`
			Center struct {
				HubID  string `json:"hub_id"`
				Name   string `json:"name"`
				Online bool   `json:"online"`
			} `json:"center"`
		}
		if err := call(ctx, http.MethodGet, "/api/v1/admin/cli/mesh", nil, &mesh); err != nil && ctx.Err() != nil {
			return err
		} else if err == nil {
			if mesh.Role == "center" {
				fmt.Fprintln(out, i18n.T(l, "hub-cli.mesh_center", i18n.Args{"term": mesh.Term}))
			} else {
				state := i18n.T(l, "hub-cli.center_online")
				if !mesh.Center.Online {
					state = i18n.T(l, "hub-cli.center_offline")
				}
				fmt.Fprintln(out, i18n.T(l, "hub-cli.mesh_member", i18n.Args{
					"name":  clitext.Inert(mesh.Center.Name),
					"id":    clitext.Inert(mesh.Center.HubID),
					"state": state,
					"term":  mesh.Term,
				}))
			}
		}
		if len(res.Peers) == 0 {
			fmt.Fprintln(out, i18n.T(l, "hub-cli.peers_empty"))
		}
		for _, p := range res.Peers {
			role := p.Role
			if p.Role == "center" {
				role = i18n.T(l, "hub-cli.role_center")
			} else if p.Role == "member" {
				role = i18n.T(l, "hub-cli.role_member")
			}
			fmt.Fprintln(out, i18n.T(l, "hub-cli.peer_line", i18n.Args{
				"id":       clitext.Inert(p.HubID),
				"name":     clitext.Inert(p.Name),
				"role":     clitext.Inert(role),
				"state":    formatPeerState(l, p.State, p.RTTMS, p.Error),
				"machines": peercount.FormatMachines(l, p.Machines, p.MachinesRelayed, p.MachinesDirect),
			}))
		}
		for _, d := range res.Discovered {
			fmt.Fprintln(out, i18n.T(l, "hub-cli.discovered", i18n.Args{
				"id":        clitext.Inert(d.HubID),
				"name":      clitext.Inert(d.Name),
				"addresses": clitext.Inert(strings.Join(d.Addresses, " ")),
			}))
		}
		return nil
	case "remove":
		if err := call(ctx, http.MethodDelete, "/api/v1/admin/cli/peers/"+args[1], nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(out, i18n.T(l, "hub-cli.peer_removed"))
		return nil
	case "center":
		target, confirm := "", false
		for _, a := range args[1:] {
			if a == "--confirm" {
				confirm = true
			} else {
				target = a
			}
		}
		if target == "" {
			var health struct {
				HubID string `json:"hub_id"`
			}
			if err := call(ctx, http.MethodGet, "/api/v1/health", nil, &health); err != nil {
				return err
			}
			target = health.HubID
		}
		var res struct {
			Term   int64 `json:"term"`
			Center struct {
				Name string `json:"name"`
			} `json:"center"`
		}
		err := call(ctx, http.MethodPost, "/api/v1/admin/cli/peers/"+target+"/center", map[string]bool{"confirm": confirm}, &res)
		if err != nil {
			var coded interface{ Code() string }
			if errors.As(err, &coded) && coded.Code() == "confirm_required" {
				return &cliError{i18n.T(l, "hub-cli.center_confirm_hint", i18n.Args{"error": err}), err}
			}
			return err
		}
		fmt.Fprintln(out, i18n.T(l, "hub-cli.center_now", i18n.Args{"name": clitext.Inert(res.Center.Name), "term": res.Term}))
		return nil
	}
	return fmt.Errorf("unknown peer command %q", args[0])
}

// LoopbackAdminCall calls this machine's hub over loopback with the master token and bounded limit.
func LoopbackAdminCall(ctx context.Context, listen, token string, limit time.Duration, method, path string, body, out any) error {
	l := i18n.Terminal()
	_, port, err := net.SplitHostPort(listen)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n <= 0 || n > 65535 {
		return errors.New(i18n.T(l, "hub-cli.listen_invalid"))
	}
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(callCtx, method, managerconf.CLIHubURL(listen)+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", string(l))
	transport := &http.Transport{Proxy: nil, DialContext: managerconf.CLIDial}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return &cliError{text: i18n.T(l, "hub-cli.hub_unreachable"), err: ErrHubNotRunning}
		}
		if callCtx.Err() != nil {
			return fmt.Errorf("the hub at %s did not answer within %s: it may be stuck, or another program is listening on hub.json's port", req.URL.Host, limit)
		}
		return errors.New(i18n.T(l, "hub-cli.hub_unreachable"))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		why := apierr.Describe(b)
		if why == "" {
			why = resp.Status
		}
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(b, &refusal)
		return &loopbackCallErr{
			status: resp.StatusCode,
			code:   refusal.Code,
			text:   i18n.T(l, "hub-cli.hub_answered", i18n.Args{"status": resp.StatusCode, "error": why}),
		}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// RunPairPeer requests a peer pairing code from the hub and writes the code and expiry hint.
func RunPairPeer(ctx context.Context, out, errOut io.Writer, call func(ctx context.Context, method, path string, body, out any) error) error {
	var code struct {
		Code      string    `json:"code"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := call(ctx, http.MethodPost, "/api/v1/admin/cli/peers/code", nil, &code); err != nil {
		return err
	}
	fmt.Fprintln(out, code.Code)
	fmt.Fprintln(errOut, "\n"+i18n.T(i18n.Terminal(), "hub-cli.peer_code_hint", i18n.Args{
		"count":   max(1, int(time.Until(code.ExpiresAt).Round(time.Minute).Minutes())),
		"command": clitext.Named("personad hub peer add"),
	}))
	return nil
}
