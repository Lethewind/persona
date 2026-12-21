package hubcli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

type tlsStatusPayload struct {
	Enabled            bool                      `json:"enabled"`
	Managed            bool                      `json:"managed"`
	State              linkwire.TLSRotationState `json:"state"`
	Port               int                       `json:"port,omitempty"`
	FP                 string                    `json:"fp,omitempty"`
	FPNext             string                    `json:"fp_next,omitempty"`
	PreparedAt         time.Time                 `json:"prepared_at,omitzero"`
	CertExpiresAt      time.Time                 `json:"cert_expires_at,omitzero"`
	NextExpiresAt      time.Time                 `json:"next_expires_at,omitzero"`
	RotationDiagnostic string                    `json:"rotation_error,omitempty"`
}

type tlsRotatePayload struct {
	Action   linkwire.TLSRotationAction `json:"action"`
	CertFile string                     `json:"cert_file,omitempty"`
	KeyFile  string                     `json:"key_file,omitempty"`
}

type tlsRotateResult struct {
	Action        linkwire.TLSRotationAction `json:"action"`
	State         linkwire.TLSRotationState  `json:"state"`
	FP            string                     `json:"fp,omitempty"`
	FPNext        string                     `json:"fp_next,omitempty"`
	PreviousFP    string                     `json:"previous_fp,omitempty"`
	PreparedAt    time.Time                  `json:"prepared_at,omitzero"`
	CertExpiresAt time.Time                  `json:"cert_expires_at,omitzero"`
	NextExpiresAt time.Time                  `json:"next_expires_at,omitzero"`
}

// TLS runs `personad hub tls status | rotate --prepare [--cert --key] | rotate --commit | rotate --abort`.
func TLS(ctx context.Context, args []string, out io.Writer) error {
	return tlsWithTarget(ctx, Word, args, out, nil)
}

type tlsCallTarget struct {
	baseURL   string
	token     string
	transport http.RoundTripper
}

func tlsWithTarget(ctx context.Context, prefix string, args []string, out io.Writer, target *tlsCallTarget) error {
	if len(args) == 0 {
		return clitext.UsageError(tlsUsage(prefix))
	}
	sub := args[0]
	if clitext.IsHelpArg(sub) || sub == "help" {
		if len(args) > 1 {
			return clitext.UsageError(tlsUsage(prefix))
		}
		fmt.Fprintln(out, tlsUsage(prefix))
		return nil
	}
	rest := args[1:]
	switch sub {
	case "status":
		return tlsStatusCmd(ctx, prefix, rest, out, target)
	case "rotate":
		return tlsRotateCmd(ctx, prefix, rest, out, target)
	default:
		return clitext.UsageError(fmt.Sprintf("unknown tls command %q\n%s", sub, tlsUsage(prefix)))
	}
}

func tlsUsage(prefix string) string {
	cmd := clitext.CommandName() + " " + prefix + "tls"
	return "usage: " + cmd + " status [--json]\n" +
		"       " + cmd + " rotate --prepare [--cert <path> --key <path>] [--json]\n" +
		"       " + cmd + " rotate --commit [--json]\n" +
		"       " + cmd + " rotate --abort [--json]"
}

func loadLocalHubTLSTarget() (listen, token string, err error) {
	cfgPath := filepath.Join(identity.HomeDir(), "hub.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var cfg struct {
		Listen string `json:"listen"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", "", fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	token = strings.TrimSpace(cfg.Token)
	if token == "" {
		return "", "", fmt.Errorf("%s has no master token", cfgPath)
	}
	listen = cmp.Or(strings.TrimSpace(identity.Getenv("PERSONA_LISTEN")), strings.TrimSpace(cfg.Listen), ":18660")
	return listen, token, nil
}

func resolveTLSTarget(override *tlsCallTarget) (tlsCallTarget, error) {
	if override != nil {
		return *override, nil
	}
	listen, token, err := loadLocalHubTLSTarget()
	if err != nil {
		return tlsCallTarget{}, err
	}
	return tlsCallTarget{
		baseURL: managerconf.CLIHubURL(listen),
		token:   token,
		transport: &http.Transport{
			Proxy:       nil,
			DialContext: managerconf.CLIDial,
		},
	}, nil
}

func tlsStatusCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *tlsCallTarget) error {
	fs := flag.NewFlagSet(prefix+"tls status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the raw JSON response")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, tlsUsage(prefix))
			return nil
		}
		return clitext.UsageError(tlsUsage(prefix))
	}
	if fs.NArg() != 0 {
		return clitext.UsageError(tlsUsage(prefix))
	}
	target, err := resolveTLSTarget(override)
	if err != nil {
		return err
	}
	var res tlsStatusPayload
	if err := callLocalHubTLS(ctx, target, http.MethodGet, "/api/v1/admin/cli/tls/status", nil, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	formatTLSStatus(out, res)
	return nil
}

func tlsRotateCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *tlsCallTarget) error {
	fs := flag.NewFlagSet(prefix+"tls rotate", flag.ContinueOnError)
	prepare := fs.Bool("prepare", false, "stage a new TLS key pair and advertise fp_next")
	commit := fs.Bool("commit", false, "promote the staged TLS key pair to active without dropping connections")
	abort := fs.Bool("abort", false, "discard the staged TLS key pair and clear fp_next")
	certPath := fs.String("cert", "", "certificate file path for --prepare")
	keyPath := fs.String("key", "", "private key file path for --prepare")
	asJSON := fs.Bool("json", false, "print the raw JSON response")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, tlsUsage(prefix))
			return nil
		}
		return clitext.UsageError(tlsUsage(prefix))
	}
	if fs.NArg() != 0 {
		return clitext.UsageError(tlsUsage(prefix))
	}
	selected := 0
	var action linkwire.TLSRotationAction
	if *prepare {
		selected++
		action = linkwire.TLSRotationPrepare
	}
	if *commit {
		selected++
		action = linkwire.TLSRotationCommit
	}
	if *abort {
		selected++
		action = linkwire.TLSRotationAbort
	}
	if selected != 1 {
		return clitext.UsageError("choose exactly one of --prepare, --commit, or --abort\n" + tlsUsage(prefix))
	}
	cert := strings.TrimSpace(*certPath)
	key := strings.TrimSpace(*keyPath)
	if action != linkwire.TLSRotationPrepare && (cert != "" || key != "") {
		return clitext.UsageError("--cert and --key are only valid with --prepare\n" + tlsUsage(prefix))
	}
	if (cert != "") != (key != "") {
		return clitext.UsageError("--cert and --key must be provided together\n" + tlsUsage(prefix))
	}
	if cert != "" {
		absCert, err := filepath.Abs(cert)
		if err != nil {
			return fmt.Errorf("resolve --cert path: %w", err)
		}
		absKey, err := filepath.Abs(key)
		if err != nil {
			return fmt.Errorf("resolve --key path: %w", err)
		}
		cert, key = absCert, absKey
	}
	target, err := resolveTLSTarget(override)
	if err != nil {
		return err
	}
	var res tlsRotateResult
	req := tlsRotatePayload{Action: action, CertFile: cert, KeyFile: key}
	if err := callLocalHubTLS(ctx, target, http.MethodPost, "/api/v1/admin/cli/tls/rotate", req, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	formatTLSRotate(out, res)
	return nil
}

func callLocalHubTLS(ctx context.Context, target tlsCallTarget, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(target.baseURL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+target.token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout:   15 * time.Second,
		Transport: target.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("contact local hub TLS endpoint: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		why := apierr.Describe(raw)
		if why == "" {
			why = strings.TrimSpace(string(raw))
		}
		if why == "" {
			why = resp.Status
		}
		return fmt.Errorf("hub TLS command failed (%d): %s", resp.StatusCode, why)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode hub TLS response: %w", err)
		}
	}
	return nil
}

func encodeIndentedJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func formatTLSStatus(out io.Writer, st tlsStatusPayload) {
	mode := "external"
	if st.Managed {
		mode = "managed"
	}
	enabled := "disabled"
	if st.Enabled {
		enabled = "enabled"
	}
	fmt.Fprintf(out, "TLS: %s (%s)\n", enabled, mode)
	fmt.Fprintf(out, "State: %s\n", st.State)
	if st.Port > 0 {
		fmt.Fprintf(out, "Port: %d\n", st.Port)
	}
	if st.FP != "" {
		fmt.Fprintf(out, "FP: %s\n", st.FP)
	}
	if st.FPNext != "" {
		fmt.Fprintf(out, "FP Next: %s\n", st.FPNext)
	}
	if !st.PreparedAt.IsZero() {
		fmt.Fprintf(out, "Prepared At: %s\n", st.PreparedAt.UTC().Format(time.RFC3339))
	}
	if !st.CertExpiresAt.IsZero() {
		fmt.Fprintf(out, "Cert Expires: %s\n", st.CertExpiresAt.UTC().Format(time.RFC3339))
	}
	if !st.NextExpiresAt.IsZero() {
		fmt.Fprintf(out, "Next Expires: %s\n", st.NextExpiresAt.UTC().Format(time.RFC3339))
	}
	if st.RotationDiagnostic != "" {
		fmt.Fprintf(out, "Rotation Error: %s\n", st.RotationDiagnostic)
	}
}

func formatTLSRotate(out io.Writer, res tlsRotateResult) {
	fmt.Fprintf(out, "Action: %s\n", res.Action)
	fmt.Fprintf(out, "State: %s\n", res.State)
	if res.PreviousFP != "" {
		fmt.Fprintf(out, "Previous FP: %s\n", res.PreviousFP)
	}
	if res.FP != "" {
		fmt.Fprintf(out, "FP: %s\n", res.FP)
	}
	if res.FPNext != "" {
		fmt.Fprintf(out, "FP Next: %s\n", res.FPNext)
	}
	if !res.PreparedAt.IsZero() {
		fmt.Fprintf(out, "Prepared At: %s\n", res.PreparedAt.UTC().Format(time.RFC3339))
	}
	if !res.CertExpiresAt.IsZero() {
		fmt.Fprintf(out, "Cert Expires: %s\n", res.CertExpiresAt.UTC().Format(time.RFC3339))
	}
	if !res.NextExpiresAt.IsZero() {
		fmt.Fprintf(out, "Next Expires: %s\n", res.NextExpiresAt.UTC().Format(time.RFC3339))
	}
}
