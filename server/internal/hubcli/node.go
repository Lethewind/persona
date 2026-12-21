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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errLocalHubDown = errors.New("hub not running")

type nodeRevokeRequest struct {
	Reason string `json:"reason,omitempty"`
}

type nodeRevocationItem struct {
	MachineID  wireids.MachineID  `json:"machine_id"`
	MachineUID devicewire.NodeUID `json:"machine_uid,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	RevokedBy  string             `json:"revoked_by,omitempty"`
	RevokedAt  time.Time          `json:"revoked_at"`
}

type nodeRevokeResponse struct {
	OK                 bool               `json:"ok"`
	Offline            bool               `json:"offline,omitempty"`
	Revocation         nodeRevocationItem `json:"revocation"`
	CredentialsRevoked int                `json:"credentials_revoked"`
	ConnectorRevoked   bool               `json:"connector_revoked"`
	AlreadyRevoked     bool               `json:"already_revoked,omitempty"`
	MembersNotified    []wireids.HubID    `json:"members_notified,omitempty"`
	MembersDeferred    []wireids.HubID    `json:"members_deferred,omitempty"`
}

type nodeUnrevokeResponse struct {
	OK              bool              `json:"ok"`
	Offline         bool              `json:"offline,omitempty"`
	MachineID       wireids.MachineID `json:"machine_id"`
	Unrevoked       bool              `json:"unrevoked"`
	RePairRequired  bool              `json:"re_pair_required"`
	MembersNotified []wireids.HubID   `json:"members_notified,omitempty"`
	MembersDeferred []wireids.HubID   `json:"members_deferred,omitempty"`
}

type nodeRevokedListResponse struct {
	Offline bool                 `json:"offline,omitempty"`
	Revoked []nodeRevocationItem `json:"revoked"`
}

type nodeOfflineAudit struct {
	Reason             string `json:"reason,omitempty"`
	CredentialsRevoked int    `json:"credentials_revoked,omitempty"`
	ConnectorRevoked   bool   `json:"connector_revoked,omitempty"`
	Unrevoked          bool   `json:"unrevoked,omitempty"`
	RePairRequired     bool   `json:"re_pair_required,omitempty"`
	Via                string `json:"via"`
}

type nodeCallTarget struct {
	baseURL     string
	token       string
	databaseURL string
	transport   http.RoundTripper
}

// Node runs `personad hub node revoke <machine-id> [--reason ...] | unrevoke <machine-id> | revoked`.
func Node(ctx context.Context, args []string, out io.Writer) error {
	return nodeWithTarget(ctx, Word, args, out, nil)
}

func nodeUsage(prefix string) string {
	cmd := clitext.CommandName() + " " + prefix + "node"
	return "usage: " + cmd + " revoke <machine-id> [--reason <text>] [--json]\n" +
		"       " + cmd + " unrevoke <machine-id> [--json]\n" +
		"       " + cmd + " revoked [--json]"
}

func nodeWithTarget(ctx context.Context, prefix string, args []string, out io.Writer, override *nodeCallTarget) error {
	if len(args) == 0 {
		return clitext.UsageError(nodeUsage(prefix))
	}
	sub := args[0]
	if clitext.IsHelpArg(sub) || sub == "help" {
		if len(args) > 1 {
			return clitext.UsageError(nodeUsage(prefix))
		}
		fmt.Fprintln(out, nodeUsage(prefix))
		return nil
	}
	rest := args[1:]
	switch sub {
	case "revoke":
		return nodeRevokeCmd(ctx, prefix, rest, out, override)
	case "unrevoke":
		return nodeUnrevokeCmd(ctx, prefix, rest, out, override)
	case "revoked":
		return nodeRevokedCmd(ctx, prefix, rest, out, override)
	default:
		return clitext.UsageError(fmt.Sprintf("unknown node command %q\n%s", sub, nodeUsage(prefix)))
	}
}

func parseInterleavedFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	return pos, nil
}

func resolveNodeTarget(override *nodeCallTarget) (nodeCallTarget, error) {
	if override != nil {
		return *override, nil
	}
	cfgPath := filepath.Join(identity.HomeDir(), "hub.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nodeCallTarget{}, fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var cfg struct {
		Listen      string `json:"listen"`
		Token       string `json:"token"`
		DatabaseURL string `json:"database_url"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nodeCallTarget{}, fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	listen := cmp.Or(strings.TrimSpace(identity.Getenv("PERSONA_LISTEN")), strings.TrimSpace(cfg.Listen), ":18660")
	dbURL := cmp.Or(strings.TrimSpace(identity.Getenv("PERSONA_DATABASE_URL")), strings.TrimSpace(cfg.DatabaseURL))
	token := strings.TrimSpace(cfg.Token)
	if token == "" && dbURL == "" {
		return nodeCallTarget{}, fmt.Errorf("%s has no master token or database_url", cfgPath)
	}
	return nodeCallTarget{
		baseURL:     managerconf.CLIHubURL(listen),
		token:       token,
		databaseURL: dbURL,
		transport: &http.Transport{
			Proxy:       nil,
			DialContext: managerconf.CLIDial,
		},
	}, nil
}

func callLocalHubNode(ctx context.Context, target nodeCallTarget, method, path string, body, out any) error {
	if target.token == "" || target.baseURL == "" {
		return errLocalHubDown
	}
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
		Timeout:   20 * time.Second,
		Transport: target.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var ne *net.OpError
		if errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &ne) {
			return fmt.Errorf("%w: %v", errLocalHubDown, err)
		}
		return fmt.Errorf("contact local hub node endpoint: %w", err)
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
		return fmt.Errorf("hub node command failed (%d): %s", resp.StatusCode, why)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode hub node response: %w", err)
		}
	}
	return nil
}

func validNodeMachineID(raw string) (wireids.MachineID, error) {
	if raw == "" {
		return "", errors.New("machine_id is required")
	}
	if len(raw) > 128 {
		return "", errors.New("machine_id exceeds 128 bytes")
	}
	if !utf8.ValidString(raw) {
		return "", errors.New("machine_id must be valid UTF-8")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", errors.New("machine_id must not contain whitespace or control characters")
		}
	}
	return wireids.MachineID(raw), nil
}

func clipNodeReason(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func nodeRevokeCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *nodeCallTarget) error {
	fs := flag.NewFlagSet(prefix+"node revoke", flag.ContinueOnError)
	reason := fs.String("reason", "", "reason for revoking the compromised node")
	asJSON := fs.Bool("json", false, "print the raw JSON response")
	fs.SetOutput(io.Discard)
	pos, err := parseInterleavedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, nodeUsage(prefix))
			return nil
		}
		return clitext.UsageError(nodeUsage(prefix))
	}
	if len(pos) != 1 {
		return clitext.UsageError(nodeUsage(prefix))
	}
	mid, err := validNodeMachineID(pos[0])
	if err != nil {
		return err
	}
	clippedReason := clipNodeReason(*reason, 500)
	target, err := resolveNodeTarget(override)
	if err != nil {
		return err
	}

	var res nodeRevokeResponse
	path := "/api/v1/admin/cli/nodes/" + url.PathEscape(string(mid)) + "/revoke"
	err = callLocalHubNode(ctx, target, http.MethodPost, path, nodeRevokeRequest{Reason: clippedReason}, &res)
	if errors.Is(err, errLocalHubDown) && target.databaseURL != "" {
		res, err = revokeNodeOfflinePG(ctx, target.databaseURL, mid, clippedReason)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	formatNodeRevoke(out, res)
	return nil
}

func nodeUnrevokeCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *nodeCallTarget) error {
	fs := flag.NewFlagSet(prefix+"node unrevoke", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the raw JSON response")
	fs.SetOutput(io.Discard)
	pos, err := parseInterleavedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, nodeUsage(prefix))
			return nil
		}
		return clitext.UsageError(nodeUsage(prefix))
	}
	if len(pos) != 1 {
		return clitext.UsageError(nodeUsage(prefix))
	}
	mid, err := validNodeMachineID(pos[0])
	if err != nil {
		return err
	}
	target, err := resolveNodeTarget(override)
	if err != nil {
		return err
	}

	var res nodeUnrevokeResponse
	path := "/api/v1/admin/cli/nodes/" + url.PathEscape(string(mid)) + "/unrevoke"
	err = callLocalHubNode(ctx, target, http.MethodPost, path, struct{}{}, &res)
	if errors.Is(err, errLocalHubDown) && target.databaseURL != "" {
		res, err = unrevokeNodeOfflinePG(ctx, target.databaseURL, mid)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	formatNodeUnrevoke(out, res)
	return nil
}

func nodeRevokedCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *nodeCallTarget) error {
	fs := flag.NewFlagSet(prefix+"node revoked", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the raw JSON response")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, nodeUsage(prefix))
			return nil
		}
		return clitext.UsageError(nodeUsage(prefix))
	}
	if fs.NArg() != 0 {
		return clitext.UsageError(nodeUsage(prefix))
	}
	target, err := resolveNodeTarget(override)
	if err != nil {
		return err
	}

	var res nodeRevokedListResponse
	err = callLocalHubNode(ctx, target, http.MethodGet, "/api/v1/admin/cli/nodes/revoked", nil, &res)
	if errors.Is(err, errLocalHubDown) && target.databaseURL != "" {
		res, err = listRevokedOfflinePG(ctx, target.databaseURL)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	formatNodeRevokedList(out, res)
	return nil
}

func resolveOfflineMachineUID(ctx context.Context, database *db.DB, mid wireids.MachineID) (devicewire.NodeUID, []wireids.MachineID) {
	var raw json.RawMessage
	ok, err := database.Setting(ctx, "hub.machine_entries", &raw)
	if err != nil || !ok || len(raw) == 0 {
		return "", nil
	}
	var entries map[string]map[string]struct {
		Info struct {
			MachineUID devicewire.NodeUID `json:"machine_uid"`
		} `json:"info"`
	}
	if json.Unmarshal(raw, &entries) != nil {
		return "", nil
	}
	var foundUID devicewire.NodeUID
	for _, byMid := range entries {
		if e, exists := byMid[string(mid)]; exists && e.Info.MachineUID != "" {
			foundUID = e.Info.MachineUID
			break
		}
	}
	if foundUID == "" {
		return "", nil
	}
	var aliases []wireids.MachineID
	seen := map[wireids.MachineID]bool{mid: true}
	for _, byMid := range entries {
		for otherID, e := range byMid {
			omid := wireids.MachineID(otherID)
			if e.Info.MachineUID == foundUID && !seen[omid] {
				seen[omid] = true
				aliases = append(aliases, omid)
			}
		}
	}
	return foundUID, aliases
}

func revokeNodeOfflinePG(ctx context.Context, databaseURL string, mid wireids.MachineID, reason string) (nodeRevokeResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	reason = clipNodeReason(reason, 500)
	database, err := db.Open(ctx, databaseURL, db.HubSet)
	if err != nil {
		return nodeRevokeResponse{}, db.SanitizeOpenError(err)
	}
	defer database.Close()
	uid, aliases := resolveOfflineMachineUID(ctx, database, mid)
	r, err := database.RevokeMachine(ctx, mid, uid, reason, "cli-offline")
	if err != nil {
		return nodeRevokeResponse{}, err
	}
	credCount := len(r.RevokedTokenIDs)
	connRevoked := r.ConnectorRevoked
	for _, aliasID := range aliases {
		if ar, aErr := database.RevokeMachine(ctx, aliasID, uid, reason, "cli-offline"); aErr == nil {
			credCount += len(ar.RevokedTokenIDs)
			connRevoked = connRevoked || ar.ConnectorRevoked
		}
	}
	detail, _ := json.Marshal(nodeOfflineAudit{
		Reason:             reason,
		CredentialsRevoked: credCount,
		ConnectorRevoked:   connRevoked,
		Via:                "cli-offline",
	})
	_ = database.AddMachineAudit(ctx, string(mid), "revoke", "cli-offline", detail)
	return nodeRevokeResponse{
		OK:      true,
		Offline: true,
		Revocation: nodeRevocationItem{
			MachineID:  r.Record.MachineID,
			MachineUID: r.Record.MachineUID,
			Reason:     r.Record.Reason,
			RevokedBy:  r.Record.RevokedBy,
			RevokedAt:  r.Record.RevokedAt,
		},
		CredentialsRevoked: credCount,
		ConnectorRevoked:   connRevoked,
		AlreadyRevoked:     r.AlreadyRevoked,
	}, nil
}

func unrevokeNodeOfflinePG(ctx context.Context, databaseURL string, mid wireids.MachineID) (nodeUnrevokeResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	database, err := db.Open(ctx, databaseURL, db.HubSet)
	if err != nil {
		return nodeUnrevokeResponse{}, db.SanitizeOpenError(err)
	}
	defer database.Close()
	list, _ := database.ListMachineRevocations(ctx)
	var targetUID devicewire.NodeUID
	for _, row := range list {
		if row.MachineID == mid && row.MachineUID != "" {
			targetUID = row.MachineUID
			break
		}
	}
	removed, err := database.UnrevokeMachine(ctx, mid)
	if err != nil {
		return nodeUnrevokeResponse{}, err
	}
	if targetUID != "" {
		for _, row := range list {
			if row.MachineID != mid && row.MachineUID == targetUID {
				if aRemoved, aErr := database.UnrevokeMachine(ctx, row.MachineID); aErr == nil && aRemoved {
					removed = true
				}
			}
		}
	}
	detail, _ := json.Marshal(nodeOfflineAudit{
		Unrevoked:      removed,
		RePairRequired: true,
		Via:            "cli-offline",
	})
	_ = database.AddMachineAudit(ctx, string(mid), "unrevoke", "cli-offline", detail)
	return nodeUnrevokeResponse{
		OK:             true,
		Offline:        true,
		MachineID:      mid,
		Unrevoked:      removed,
		RePairRequired: true,
	}, nil
}

func listRevokedOfflinePG(ctx context.Context, databaseURL string) (nodeRevokedListResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	database, err := db.Open(ctx, databaseURL, db.HubSet)
	if err != nil {
		return nodeRevokedListResponse{}, db.SanitizeOpenError(err)
	}
	defer database.Close()
	list, err := database.ListMachineRevocations(ctx)
	if err != nil {
		return nodeRevokedListResponse{}, err
	}
	out := make([]nodeRevocationItem, len(list))
	for i, r := range list {
		out[i] = nodeRevocationItem{
			MachineID:  r.MachineID,
			MachineUID: r.MachineUID,
			Reason:     r.Reason,
			RevokedBy:  r.RevokedBy,
			RevokedAt:  r.RevokedAt,
		}
	}
	return nodeRevokedListResponse{Offline: true, Revoked: out}, nil
}

func formatHubIDList(ids []wireids.HubID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = clitext.Inert(string(id))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func formatNodeRevoke(out io.Writer, res nodeRevokeResponse) {
	mode := "live"
	if res.Offline {
		mode = "offline-db"
	}
	fmt.Fprintf(out, "Revoked: %s (%s)\n", clitext.Inert(string(res.Revocation.MachineID)), mode)
	if res.Revocation.MachineUID != "" {
		fmt.Fprintf(out, "UID: %s\n", clitext.Inert(string(res.Revocation.MachineUID)))
	}
	if res.Revocation.Reason != "" {
		fmt.Fprintf(out, "Reason: %s\n", clitext.Inert(res.Revocation.Reason))
	}
	fmt.Fprintf(out, "Credentials Revoked: %d (connector: %v)\n", res.CredentialsRevoked, res.ConnectorRevoked)
	if len(res.MembersNotified) > 0 {
		fmt.Fprintf(out, "Members Notified: %s\n", formatHubIDList(res.MembersNotified))
	}
	if len(res.MembersDeferred) > 0 {
		fmt.Fprintf(out, "Members Deferred (sync on reconnect): %s\n", formatHubIDList(res.MembersDeferred))
	}
}

func formatNodeUnrevoke(out io.Writer, res nodeUnrevokeResponse) {
	mode := "live"
	if res.Offline {
		mode = "offline-db"
	}
	if res.Unrevoked {
		fmt.Fprintf(out, "Unrevoked: %s (%s) — previously revoked credentials stay invalid; re-pair required\n", clitext.Inert(string(res.MachineID)), mode)
	} else {
		fmt.Fprintf(out, "Not revoked: %s (%s)\n", clitext.Inert(string(res.MachineID)), mode)
	}
	if len(res.MembersNotified) > 0 {
		fmt.Fprintf(out, "Members Notified: %s\n", formatHubIDList(res.MembersNotified))
	}
	if len(res.MembersDeferred) > 0 {
		fmt.Fprintf(out, "Members Deferred (sync on reconnect): %s\n", formatHubIDList(res.MembersDeferred))
	}
}

func formatNodeRevokedList(out io.Writer, res nodeRevokedListResponse) {
	if len(res.Revoked) == 0 {
		fmt.Fprintln(out, "No revoked machines.")
		return
	}
	for _, r := range res.Revoked {
		line := clitext.Inert(string(r.MachineID))
		if r.MachineUID != "" {
			line += " uid=" + clitext.Inert(string(r.MachineUID))
		}
		if !r.RevokedAt.IsZero() {
			line += " at=" + r.RevokedAt.UTC().Format(time.RFC3339)
		}
		if r.RevokedBy != "" {
			line += " by=" + clitext.Inert(r.RevokedBy)
		}
		if r.Reason != "" {
			line += " reason=" + clitext.Inert(r.Reason)
		}
		fmt.Fprintln(out, line)
	}
}
