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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
)

// PoolUsage is `personad pool …`: execution pools from a terminal or a script over the hub's existing
// /api/v1/execution/pools endpoints (docs/assistant/execution-pools.md).
const PoolUsage = `  personad pool list [--kind node|api|all] [--json]
                           the saved execution pools (node pools by default) with their models, ready computers and slots
  personad pool show <id> [--json]
                           one pool's ordered candidates and readiness
  personad pool resolve <id> [--model <m>] [--effort <e>] [--project <p>] [--machine <m>] [--json]
                           dry-run which computer, launcher and candidate the pool would dispatch to, with the verdict
  personad pool save <id> --file <path|-> [--revision <n>] [--json]
                           create or update a pool from a JSON pool config (stdin with -)
  personad pool delete <id> [--revision <n>] [--json]
                           delete a saved pool
  personad pool rollback [--revision <n>] [--json]
                           restore a rollback point (the latest without --revision)
                           every pool command talks to the local hub; --hub <url> --token-file <path> for another one`

const (
	poolsPath         = "/api/v1/execution/pools"
	poolMaxRespBytes  = 2 << 20
	poolMaxInputBytes = 1 << 20
	poolTimeout       = 20 * time.Second
)

// poolChange is the read-back of a pool save, delete or rollback.
type poolChange struct {
	OK       bool                       `json:"ok"`
	Revision int64                      `json:"revision"`
	Pool     *proto.ExecutionPoolConfig `json:"pool,omitempty"`
}

// poolSaveBody is PUT /api/v1/execution/pools/{id}: a pool config with the optional revision it was read at.
type poolSaveBody struct {
	proto.ExecutionPoolConfig
	Revision *int64 `json:"revision,omitempty"`
}

// Pool runs `personad pool list|show|resolve|save|delete|rollback …`.
func Pool(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	return pool(ctx, args, stdin, stdout, poolLocalHub)
}

func pool(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, local func() (string, string, error)) error {
	usage := clitext.Named("usage:\n" + PoolUsage)
	if len(args) == 0 {
		return clitext.UsageError(usage)
	}
	if sub := args[0]; clitext.IsHelpArg(sub) || sub == "-help" || sub == "help" {
		if len(args) > 1 {
			return clitext.UsageError(usage)
		}
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}

	sub := args[0]
	fs := flag.NewFlagSet("pool "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hub := fs.String("hub", "", "")
	tokenFile := fs.String("token-file", "", "")
	asJSON := fs.Bool("json", false, "")
	var kind, model, effort, project, machine, file, revision string
	positional := 1
	switch sub {
	case "list":
		fs.StringVar(&kind, "kind", "", "")
		positional = 0
	case "show":
	case "resolve":
		fs.StringVar(&model, "model", "", "")
		fs.StringVar(&effort, "effort", "", "")
		fs.StringVar(&project, "project", "", "")
		fs.StringVar(&machine, "machine", "", "")
	case "save":
		fs.StringVar(&file, "file", "", "")
		fs.StringVar(&revision, "revision", "", "")
	case "delete":
		fs.StringVar(&revision, "revision", "", "")
	case "rollback":
		fs.StringVar(&revision, "revision", "", "")
		positional = 0
	default:
		return clitext.UsageError(fmt.Sprintf("unknown pool command %q\n%s", sub, usage))
	}
	rest, err := poolParse(fs, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	}
	if err != nil {
		return clitext.UsageError(err.Error() + "\n" + usage)
	}
	if len(rest) != positional {
		return clitext.UsageError(usage)
	}
	var id string
	if positional == 1 {
		if id = strings.TrimSpace(rest[0]); !hubclient.ValidID(id) {
			return clitext.UsageError("invalid pool id")
		}
	}
	switch kind {
	case "", "all", string(proto.ExecutionPoolNode), string(proto.ExecutionPoolAPI):
	default:
		return clitext.UsageError("invalid --kind: expected node, api or all")
	}
	var rev *int64
	if strings.TrimSpace(revision) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(revision), 10, 64)
		if err != nil || n < 0 {
			return clitext.UsageError("invalid --revision: expected a non-negative number")
		}
		rev = &n
	}
	var saveBody []byte
	if sub == "save" {
		if strings.TrimSpace(file) == "" {
			return clitext.UsageError("pool save needs --file <path|->")
		}
		// Read and check the file before contacting the hub, so a bad file is a usage mistake, not a hub error.
		if saveBody, err = poolSavePayload(file, stdin, id, rev); err != nil {
			return err
		}
	}

	client, err := poolClient(*hub, *tokenFile, local)
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		var cat proto.ExecutionPoolCatalogView
		if _, err := client.JSON(ctx, http.MethodGet, poolsPath, nil, poolMaxRespBytes, &cat); err != nil {
			return err
		}
		pools := filterPools(cat.Pools, kind)
		if *asJSON {
			return encodeIndentedJSON(stdout, pools)
		}
		return printPoolList(stdout, pools)
	case "show":
		var view proto.ExecutionPoolView
		if _, err := client.JSON(ctx, http.MethodGet, poolsPath+"/"+url.PathEscape(id), nil, poolMaxRespBytes, &view); err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(stdout, view)
		}
		return printPoolDetail(stdout, view)
	case "resolve":
		req := proto.ExecutionPoolResolveRequest{
			Pool:         id,
			Project:      strings.TrimSpace(project),
			SpecOverride: proto.ExecutionSpec{Model: strings.TrimSpace(model), Effort: strings.TrimSpace(effort)},
		}
		if m := strings.TrimSpace(machine); m != "" {
			req.StickyMachine, req.AllowedMachines = m, []string{m}
		}
		body, err := json.Marshal(req)
		if err != nil {
			return err
		}
		var res proto.ExecutionPoolResolveResult
		if err := client.WriteJSON(ctx, http.MethodPost, poolsPath+"/resolve", nil, body, poolMaxRespBytes, &res); err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(stdout, res)
		}
		return printPoolResolve(stdout, res)
	case "save":
		var out poolChange
		if err := client.WriteJSON(ctx, http.MethodPut, poolsPath+"/"+url.PathEscape(id), nil, saveBody, poolMaxRespBytes, &out); err != nil {
			return err
		}
		return printPoolChange(stdout, *asJSON, out, "saved pool "+id)
	case "delete":
		var q url.Values
		if rev != nil {
			q = url.Values{"revision": {strconv.FormatInt(*rev, 10)}}
		}
		var out poolChange
		if err := client.WriteJSON(ctx, http.MethodDelete, poolsPath+"/"+url.PathEscape(id), q, nil, poolMaxRespBytes, &out); err != nil {
			return err
		}
		return printPoolChange(stdout, *asJSON, out, "deleted pool "+id)
	default: // rollback
		body, err := json.Marshal(struct {
			Revision *int64 `json:"revision,omitempty"`
		}{rev})
		if err != nil {
			return err
		}
		var out poolChange
		if err := client.WriteJSON(ctx, http.MethodPost, poolsPath+"/rollback", nil, body, poolMaxRespBytes, &out); err != nil {
			return err
		}
		return printPoolChange(stdout, *asJSON, out, "rolled back pools")
	}
}

// poolParse accepts flags before and after the positional id, as `personad pool show <id> --json` reads naturally.
func poolParse(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return rest, nil
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
}

// poolSavePayload reads a pool config, rejects fields this hub's pool shape does not have (so a typo is not silently
// dropped), and stamps the id from the command line and the optional --revision.
func poolSavePayload(file string, stdin io.Reader, id string, rev *int64) ([]byte, error) {
	var raw []byte
	var err error
	if f := strings.TrimSpace(file); f == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, poolMaxInputBytes+1))
	} else {
		var fh *os.File
		if fh, err = os.Open(f); err == nil {
			raw, err = io.ReadAll(io.LimitReader(fh, poolMaxInputBytes+1))
			fh.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read pool file: %w", err)
	}
	if len(raw) > poolMaxInputBytes {
		return nil, clitext.UsageError("pool file is larger than 1 MiB")
	}
	var in poolSaveBody
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, clitext.UsageError("invalid pool JSON: " + err.Error())
	}
	if dec.More() {
		return nil, clitext.UsageError("invalid pool JSON: more than one value")
	}
	if in.ID != "" && string(in.ID) != id {
		return nil, clitext.UsageError(fmt.Sprintf("pool file names id %q, not %q", in.ID, id))
	}
	in.ID = proto.ExecutionPoolID(id)
	if rev != nil {
		in.Revision = rev
	}
	return json.Marshal(in)
}

// poolClient talks to the local hub by default. Another hub needs --hub and --token-file together: the local owner
// token is never sent to a caller-supplied URL.
func poolClient(hub, tokenFile string, local func() (string, string, error)) (*hubclient.Client, error) {
	hub, tokenFile = strings.TrimSpace(hub), strings.TrimSpace(tokenFile)
	var token string
	if hub == "" && tokenFile == "" {
		var err error
		if hub, token, err = local(); err != nil {
			return nil, err
		}
	} else {
		if hub == "" || tokenFile == "" {
			return nil, clitext.UsageError("supply --hub and --token-file together")
		}
		var err error
		if token, err = hubclient.Token(tokenFile, ""); err != nil {
			return nil, errors.New("cannot read the hub token file")
		}
	}
	base, err := hubclient.BaseURL(hub)
	if err != nil {
		return nil, clitext.UsageError("invalid --hub: " + err.Error())
	}
	return hubclient.New(base, token, i18n.Terminal(), poolTimeout), nil
}

// poolLocalHub is this machine's hub from hub.json (PERSONA_LISTEN overrides its address), as `personad settings`.
func poolLocalHub() (string, string, error) {
	var cfg struct {
		Listen string `json:"listen"`
		Token  string `json:"token"`
	}
	b, err := os.ReadFile(filepath.Join(identity.HomeDir(), "hub.json"))
	if err != nil || json.Unmarshal(b, &cfg) != nil || strings.TrimSpace(cfg.Token) == "" {
		return "", "", errors.New("cannot load the local hub settings, use --hub and --token-file")
	}
	if listen := strings.TrimSpace(identity.Getenv("PERSONA_LISTEN")); listen != "" {
		cfg.Listen = listen
	}
	return managerconf.CLIHubURL(cfg.Listen), strings.TrimSpace(cfg.Token), nil
}

func poolKind(k proto.ExecutionPoolKind) proto.ExecutionPoolKind {
	if k == "" {
		return proto.ExecutionPoolNode
	}
	return k
}

// filterPools keeps node pools by default, kind's pools when named, and every pool for "all"; never nil, so --json
// prints [] for none.
func filterPools(pools []proto.ExecutionPoolView, kind string) []proto.ExecutionPoolView {
	if kind == "" {
		kind = string(proto.ExecutionPoolNode)
	}
	out := []proto.ExecutionPoolView{}
	for _, p := range pools {
		if kind == "all" || string(poolKind(p.Kind)) == kind {
			out = append(out, p)
		}
	}
	return out
}

// poolCandidates is the pool's ordered candidates; a single-candidate pool keeps it in the flat fields.
func poolCandidates(p proto.ExecutionPoolConfig) []proto.ExecutionPoolCandidate {
	if len(p.Candidates) > 0 {
		return p.Candidates
	}
	if p.Spec == (proto.ExecutionSpec{}) && p.Launcher == "" && p.Speed == "" && p.PermissionMode == "" {
		return nil
	}
	return []proto.ExecutionPoolCandidate{{Spec: p.Spec, Launcher: p.Launcher, Speed: p.Speed, PermissionMode: p.PermissionMode}}
}

func poolModels(p proto.ExecutionPoolConfig) string {
	var models []string
	seen := map[string]bool{}
	for _, c := range poolCandidates(p) {
		if m := strings.TrimSpace(c.Spec.Model); m != "" && !seen[m] {
			seen[m] = true
			models = append(models, m)
		}
	}
	switch len(models) {
	case 0:
		return "(default)"
	case 1:
		return models[0]
	}
	return fmt.Sprintf("%s (+%d fallback: %s)", models[0], len(models)-1, strings.Join(models[1:], ", "))
}

func poolTitle(p proto.ExecutionPoolConfig) string {
	if p.Name != "" && p.Name != p.ID.String() {
		return fmt.Sprintf("%s (%s)", p.ID, p.Name)
	}
	return p.ID.String()
}

func poolSlots(active, limit int) string {
	if limit > 0 {
		return fmt.Sprintf("%d/%d", active, limit)
	}
	return fmt.Sprintf("%d/unlimited", active)
}

func printPoolList(w io.Writer, pools []proto.ExecutionPoolView) error {
	if len(pools) == 0 {
		_, err := fmt.Fprintln(w, "No execution pools.")
		return err
	}
	for _, p := range pools {
		kind := poolKind(p.Kind)
		ready := "-"
		if kind == proto.ExecutionPoolNode {
			ready = "none"
			if len(p.ReadyMachines) > 0 {
				ready = strings.Join(p.ReadyMachines, ",")
			}
		}
		if _, err := fmt.Fprintf(w, "%s\tkind=%s\tmodels=%s\tready=%s\tslots=%s\n", clitext.Inert(poolTitle(p.ExecutionPoolConfig)),
			clitext.Inert(string(kind)), clitext.Inert(poolModels(p.ExecutionPoolConfig)), clitext.Inert(ready), poolSlots(p.ActiveTasks, p.MaxConcurrentTasks)); err != nil {
			return err
		}
	}
	return nil
}

func specWords(s proto.ExecutionSpec) []string {
	var parts []string
	for _, kv := range [][2]string{{"runtime", s.Runtime}, {"channel", s.Channel}, {"model", s.Model}, {"effort", s.Effort}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	return parts
}

// poolLine writes "label: value" with the hub's value made inert, so a name or reason cannot steer the terminal.
func poolLine(b *strings.Builder, label, value string) {
	fmt.Fprintf(b, "%s: %s\n", label, clitext.Inert(value))
}

func printPoolDetail(w io.Writer, p proto.ExecutionPoolView) error {
	var b strings.Builder
	kind := poolKind(p.Kind)
	poolLine(&b, "pool", poolTitle(p.ExecutionPoolConfig))
	poolLine(&b, "kind", string(kind))
	if p.Description != "" {
		poolLine(&b, "description", p.Description)
	}
	if len(p.Aliases) > 0 {
		poolLine(&b, "aliases", strings.Join(p.Aliases, ", "))
	}
	if kind == proto.ExecutionPoolNode {
		members := string(p.MemberMode)
		if members == "" {
			members = string(proto.PoolMembersAutoMatching)
		}
		if len(p.Machines) > 0 {
			members += " (" + strings.Join(p.Machines, ", ") + ")"
		}
		poolLine(&b, "members", members)
		ready := "none"
		if len(p.ReadyMachines) > 0 {
			ready = strings.Join(p.ReadyMachines, ", ")
		}
		poolLine(&b, "ready", ready)
		poolLine(&b, "slots", poolSlots(p.ActiveTasks, p.MaxConcurrentTasks))
	}
	cands := poolCandidates(p.ExecutionPoolConfig)
	if len(cands) == 0 {
		poolLine(&b, "candidates", "(hub default)")
	} else {
		b.WriteString("candidates:\n")
	}
	for i, c := range cands {
		role := "fallback"
		if i == 0 {
			role = "primary"
		}
		parts := specWords(c.Spec)
		for _, kv := range [][2]string{{"launcher", c.Launcher}, {"speed", c.Speed}, {"permission", c.PermissionMode}} {
			if kv[1] != "" {
				parts = append(parts, kv[0]+"="+kv[1])
			}
		}
		fmt.Fprintf(&b, "  #%d [%s] %s\n", i+1, role, clitext.Inert(strings.Join(parts, " ")))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func printPoolResolve(w io.Writer, res proto.ExecutionPoolResolveResult) error {
	var b strings.Builder
	poolLine(&b, "pool", fmt.Sprintf("%s (%s)", res.PoolID, poolKind(res.Kind)))
	verdict := string(res.Verdict.Level)
	if res.Reason != "" {
		verdict += " (" + res.Reason + ")"
	}
	poolLine(&b, "verdict", verdict)
	if res.MatchedProject != "" {
		poolLine(&b, "project", string(res.MatchedProject))
	}
	if res.Machine != "" {
		machine := res.Machine
		if res.StickyHit {
			machine += " (sticky)"
		}
		poolLine(&b, "machine", machine)
	}
	if res.Of > 0 {
		poolLine(&b, "candidate", fmt.Sprintf("#%d of %d", res.Candidate+1, res.Of))
	}
	if parts := specWords(res.Spec); len(parts) > 0 {
		poolLine(&b, "spec", strings.Join(parts, " "))
	}
	if res.Launcher != "" {
		poolLine(&b, "launcher", res.Launcher)
	}
	if res.ResolvedCwd != "" {
		poolLine(&b, "cwd", res.ResolvedCwd)
	}
	slots := poolSlots(res.ActiveTasks, res.MaxConcurrentTasks)
	if res.Saturated {
		slots += " (saturated)"
	}
	poolLine(&b, "slots", slots)
	_, err := io.WriteString(w, b.String())
	return err
}

func printPoolChange(w io.Writer, asJSON bool, out poolChange, what string) error {
	if asJSON {
		return encodeIndentedJSON(w, out)
	}
	_, err := fmt.Fprintf(w, "%s (revision %d)\n", what, out.Revision)
	return err
}
