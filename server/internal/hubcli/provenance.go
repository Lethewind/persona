package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/managerconf"
)

type provenanceCallTarget struct {
	baseURL   string
	token     string
	transport http.RoundTripper
}

// Provenance runs `personad hub provenance list|history|rollback|staged|approve|reject`.
func Provenance(ctx context.Context, args []string, out io.Writer) error {
	return provenanceWithTarget(ctx, Word, args, out, nil)
}

func provenanceWithTarget(ctx context.Context, prefix string, args []string, out io.Writer, override *provenanceCallTarget) error {
	if len(args) == 0 || clitext.IsHelpArg(args[0]) || args[0] == "help" {
		fmt.Fprintln(out, provenanceUsage(prefix))
		return nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		return provenanceListCmd(ctx, prefix, rest, out, override)
	case "history":
		return provenanceHistoryCmd(ctx, prefix, rest, out, override)
	case "rollback":
		return provenanceRollbackCmd(ctx, prefix, rest, out, override)
	case "staged":
		return provenanceStagedCmd(ctx, prefix, rest, out, override)
	case "approve":
		return provenanceDecideCmd(ctx, prefix, "approve", rest, out, override)
	case "reject":
		return provenanceDecideCmd(ctx, prefix, "reject", rest, out, override)
	default:
		return clitext.UsageError(fmt.Sprintf("unknown provenance command %q\n%s", sub, provenanceUsage(prefix)))
	}
}

func provenanceUsage(prefix string) string {
	cmd := clitext.CommandName() + " " + prefix + "provenance"
	return "usage: " + cmd + " list [--kind <kind>] [--scope <scope>] [--name <name>] [--limit N] [--json]\n" +
		"       " + cmd + " history <artifact_id> [--limit N] [--json]\n" +
		"       " + cmd + " rollback <artifact_id> --expected <v> --target <v> [--note <text>] [--json]\n" +
		"       " + cmd + " staged [--status pending|approved|rejected] [--limit N] [--json]\n" +
		"       " + cmd + " approve <stage_id> [--by <author>] [--note <text>] [--json]\n" +
		"       " + cmd + " reject <stage_id> [--by <author>] [--note <text>] [--json]"
}

func resolveProvenanceTarget(override *provenanceCallTarget) (provenanceCallTarget, error) {
	if override != nil {
		return *override, nil
	}
	listen, token, err := loadLocalHubTarget()
	if err != nil {
		return provenanceCallTarget{}, err
	}
	return provenanceCallTarget{
		baseURL: managerconf.CLIHubURL(listen),
		token:   token,
		transport: &http.Transport{
			Proxy:       nil,
			DialContext: managerconf.CLIDial,
		},
	}, nil
}

func callLocalHubProvenance(ctx context.Context, target provenanceCallTarget, method, path string, q url.Values, body any, out any) error {
	fullURL := strings.TrimRight(target.baseURL, "/") + path
	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return err
	}
	req.Header = managerconf.CLIHubHeaders(req.URL.Path, target.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 60 * time.Second, Transport: target.transport}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("provenance request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("provenance %s %s failed (%d): %s", method, path, resp.StatusCode, clitext.Inert(strings.TrimSpace(string(raw))))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode provenance response: %w", err)
	}
	return nil
}

func provenanceListCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *provenanceCallTarget) error {
	fs := flag.NewFlagSet(prefix+"provenance list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	kind := fs.String("kind", "", "artifact kind filter")
	scope := fs.String("scope", "", "scope filter")
	name := fs.String("name", "", "artifact name filter")
	limit := fs.Int("limit", 0, "maximum items")
	asJSON := fs.Bool("json", false, "print raw JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, provenanceUsage(prefix))
			return nil
		}
		return clitext.UsageError(provenanceUsage(prefix))
	}
	if fs.NArg() != 0 || *limit < 0 {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	target, err := resolveProvenanceTarget(override)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	if *scope != "" {
		q.Set("scope", *scope)
	}
	if *name != "" {
		q.Set("name", *name)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var res assistantwire.ProvenanceListResponse
	if err := callLocalHubProvenance(ctx, target, http.MethodGet, "/api/v1/assistant/provenance", q, nil, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	fmt.Fprintf(out, "Guard mode: %s  artifacts=%d\n", clitext.Inert(string(res.GuardMode)), len(res.Items))
	for _, it := range res.Items {
		fmt.Fprintf(out, "  v%-4d %-14s %-15s pinned=%-5v %s (%s)\n",
			it.Version,
			clitext.Inert(string(it.ArtifactKind)),
			clitext.Inert(string(it.Source)),
			it.PinnedOwner,
			clitext.Inert(string(it.ArtifactID)),
			clitext.Inert(shortDigest(it.ContentDigest)),
		)
	}
	return nil
}

func provenanceHistoryCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *provenanceCallTarget) error {
	fs := flag.NewFlagSet(prefix+"provenance history", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	limit := fs.Int("limit", 0, "maximum versions")
	asJSON := fs.Bool("json", false, "print raw JSON")
	if err := fs.Parse(reorderProvenanceArgs(args, map[string]bool{"-limit": true, "--limit": true})); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, provenanceUsage(prefix))
			return nil
		}
		return clitext.UsageError(provenanceUsage(prefix))
	}
	if fs.NArg() != 1 || *limit < 0 {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	id := strings.TrimSpace(fs.Arg(0))
	if id == "" {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	target, err := resolveProvenanceTarget(override)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	path := "/api/v1/assistant/provenance/" + url.PathEscape(id) + "/history"
	var res assistantwire.ProvenanceHistoryResponse
	if err := callLocalHubProvenance(ctx, target, http.MethodGet, path, q, nil, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	fmt.Fprintf(out, "Artifact: %s  guard=%s  versions=%d\n",
		clitext.Inert(string(res.ArtifactID)), clitext.Inert(string(res.GuardMode)), len(res.Versions))
	for _, v := range res.Versions {
		machine := ""
		if v.MachineID != "" {
			machine = " machine=" + clitext.Inert(string(v.MachineID))
		}
		restored := ""
		if v.RestoredFromVersion > 0 {
			restored = fmt.Sprintf(" restored_from=v%d", v.RestoredFromVersion)
		}
		note := ""
		if v.Note != "" {
			note = " note=" + clitext.Inert(v.Note)
		}
		fmt.Fprintf(out, "  v%-4d %s %-15s pinned=%-5v author=%-12s %s%s%s%s\n",
			v.Version,
			v.CreatedAt.UTC().Format(time.RFC3339),
			clitext.Inert(string(v.Source)),
			v.PinnedOwner,
			clitext.Inert(v.Author),
			clitext.Inert(shortDigest(v.ContentDigest)),
			machine,
			restored,
			note,
		)
	}
	return nil
}

func provenanceRollbackCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *provenanceCallTarget) error {
	fs := flag.NewFlagSet(prefix+"provenance rollback", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	expected := fs.Int64("expected", 0, "expected current version (CAS)")
	targetVer := fs.Int64("target", 0, "target historical version to restore")
	note := fs.String("note", "", "optional rollback note")
	asJSON := fs.Bool("json", false, "print raw JSON")
	valueFlags := map[string]bool{"-expected": true, "--expected": true, "-target": true, "--target": true, "-note": true, "--note": true}
	if err := fs.Parse(reorderProvenanceArgs(args, valueFlags)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, provenanceUsage(prefix))
			return nil
		}
		return clitext.UsageError(provenanceUsage(prefix))
	}
	if fs.NArg() != 1 || *expected <= 0 || *targetVer <= 0 {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	id := strings.TrimSpace(fs.Arg(0))
	if id == "" {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	target, err := resolveProvenanceTarget(override)
	if err != nil {
		return err
	}
	path := "/api/v1/assistant/provenance/" + url.PathEscape(id) + "/rollback"
	req := assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: *expected,
		TargetVersion:   *targetVer,
		Note:            *note,
	}
	var res assistantwire.ProvenanceRollbackResponse
	if err := callLocalHubProvenance(ctx, target, http.MethodPost, path, nil, req, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	fmt.Fprintf(out, "Rolled back %s -> v%d (from v%d, digest=%s, resynced=%v)\n",
		clitext.Inert(string(res.Version.ArtifactID)),
		res.Version.Version,
		res.Version.RestoredFromVersion,
		clitext.Inert(shortDigest(res.Version.ContentDigest)),
		res.Resynced,
	)
	return nil
}

func provenanceStagedCmd(ctx context.Context, prefix string, args []string, out io.Writer, override *provenanceCallTarget) error {
	fs := flag.NewFlagSet(prefix+"provenance staged", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	status := fs.String("status", "", "status filter (pending|approved|rejected)")
	limit := fs.Int("limit", 0, "maximum items")
	asJSON := fs.Bool("json", false, "print raw JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, provenanceUsage(prefix))
			return nil
		}
		return clitext.UsageError(provenanceUsage(prefix))
	}
	if fs.NArg() != 0 || *limit < 0 {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	target, err := resolveProvenanceTarget(override)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *status != "" {
		q.Set("status", *status)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var res assistantwire.ProvenanceStagedListResponse
	if err := callLocalHubProvenance(ctx, target, http.MethodGet, "/api/v1/assistant/provenance/staged", q, nil, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	fmt.Fprintf(out, "Guard mode: %s  staged=%d\n", clitext.Inert(string(res.GuardMode)), len(res.Items))
	for _, st := range res.Items {
		fmt.Fprintf(out, "  %-28s %-8s base=v%-3d %-15s %s reason=%s\n",
			clitext.Inert(string(st.StageID)),
			clitext.Inert(string(st.Status)),
			st.BaseVersion,
			clitext.Inert(string(st.Source)),
			clitext.Inert(string(st.ArtifactID)),
			clitext.Inert(st.Reason),
		)
	}
	return nil
}

func provenanceDecideCmd(ctx context.Context, prefix, action string, args []string, out io.Writer, override *provenanceCallTarget) error {
	fs := flag.NewFlagSet(prefix+"provenance "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	by := fs.String("by", "", "decision author")
	note := fs.String("note", "", "decision note")
	asJSON := fs.Bool("json", false, "print raw JSON")
	valueFlags := map[string]bool{"-by": true, "--by": true, "-note": true, "--note": true}
	if err := fs.Parse(reorderProvenanceArgs(args, valueFlags)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, provenanceUsage(prefix))
			return nil
		}
		return clitext.UsageError(provenanceUsage(prefix))
	}
	if fs.NArg() != 1 {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	id := strings.TrimSpace(fs.Arg(0))
	if id == "" {
		return clitext.UsageError(provenanceUsage(prefix))
	}
	target, err := resolveProvenanceTarget(override)
	if err != nil {
		return err
	}
	path := "/api/v1/assistant/provenance/staged/" + url.PathEscape(id) + "/" + action
	req := assistantwire.ProvenanceStageDecisionRequest{DecidedBy: *by, Note: *note}
	var res assistantwire.ProvenanceStageDecisionResponse
	if err := callLocalHubProvenance(ctx, target, http.MethodPost, path, nil, req, &res); err != nil {
		return err
	}
	if *asJSON {
		return encodeIndentedJSON(out, res)
	}
	if res.Applied != nil {
		fmt.Fprintf(out, "Stage %s %s -> applied v%d (%s)\n",
			clitext.Inert(string(res.Staged.StageID)),
			clitext.Inert(string(res.Staged.Status)),
			res.Applied.Version,
			clitext.Inert(shortDigest(res.Applied.ContentDigest)),
		)
		return nil
	}
	fmt.Fprintf(out, "Stage %s %s\n",
		clitext.Inert(string(res.Staged.StageID)),
		clitext.Inert(string(res.Staged.Status)),
	)
	return nil
}

func reorderProvenanceArgs(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(append(flags, "--"), append(pos, args[i+1:]...)...)
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if valueFlags[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func shortDigest(d string) string {
	if len(d) > 19 {
		return d[:19]
	}
	return d
}
