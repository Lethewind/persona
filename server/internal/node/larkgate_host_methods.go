package node

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) larkCLIRisk(cfg proto.AssistantLark) larkRisk {
	return n.larkCLIRiskIn(context.Background(), cfg, false)
}

func (n *Node) larkCLIRiskIn(parent context.Context, cfg proto.AssistantLark, strict bool) larkRisk {
	if cfg.CLI == nil {
		cfg.CLI = &proto.LarkCLI{}
	}
	return func(words []string) string {
		key := cfg.CLI.Profile + "\x00" + strings.Join(words, " ")
		n.mu.Lock()
		r, ok := n.larkRisks[key]
		n.mu.Unlock()
		if ok && !strict {
			return r
		}
		bin := n.larkCLIBinIn(parent, cfg.CLI)
		if bin == "" {
			return ""
		}
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append(append(larkCLIProfile(cfg.CLI), words...), "--help")...)
		cmd.Env = nodeclient.LarkCLIEnv(bin, larkCLIProfile(cfg.CLI))
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		r = larkgateport.RiskOf(out, words)
		if strict {
			// A managed risk cache entry has no evidence about local side effects.
			return larkgateport.ReadonlyRisk(out, r, err, larkgate.LarkCLIKnownReads[strings.Join(words, "/")])
		}
		if r == "" || (r == larkCLIMissing && err != nil) {
			return "" // not cached: lark-cli may be updating, or missing for now; only a clean run says "no such command"
		}
		n.mu.Lock()
		if n.larkRisks == nil {
			n.larkRisks = map[string]string{}
		}
		n.larkRisks[key] = r
		n.mu.Unlock()
		return r
	}
}

func (n *Node) larkCLIBin(c *proto.LarkCLI) string {
	return n.larkCLIBinIn(context.Background(), c)
}

func (n *Node) larkCLIBinIn(parent context.Context, c *proto.LarkCLI) string {
	if parent.Err() != nil {
		return ""
	}
	bin := c.Bin
	if bin == "" {
		bin = "lark-cli"
	}
	if filepath.IsAbs(bin) {
		return bin
	}
	n.mu.Lock()
	p, ok := n.larkCLIPaths[bin]
	n.mu.Unlock()
	if ok {
		return p
	}
	if p, _ = exec.LookPath(bin); p == "" {
		ctx, cancel := context.WithTimeout(parent, 15*time.Second)
		out := larkShellOutput(ctx, localCommandPath(bin))
		cancel()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); filepath.IsAbs(last) {
			p = last
		}
	}
	if p != "" {
		n.mu.Lock()
		if n.larkCLIPaths == nil {
			n.larkCLIPaths = map[string]string{}
		}
		n.larkCLIPaths[bin] = p
		n.mu.Unlock()
	}
	return p
}

func (n *Node) larkLoginPATH() []string {
	n.mu.Lock()
	dirs, at := n.larkPATH, n.larkPATHAt
	n.mu.Unlock()
	if dirs != nil || time.Since(at) < larkLoginPATHRetry {
		return dirs
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	out := larkShellOutput(ctx, localEnvironmentRead("PATH", larkLoginPATHMark))
	cancel()
	dirs = parseLoginPATH(out)
	n.mu.Lock()
	n.larkPATHAt = time.Now()
	if dirs != nil {
		n.larkPATH = dirs
	}
	n.mu.Unlock()
	return dirs
}

func (n *Node) larkTrustedPATH(cfg proto.AssistantLark) larkExtraPATH {
	return func() []string {
		dirs := append([]string(nil), n.larkLoginPATH()...)
		if cfg.CLI != nil {
			if bin := n.larkCLIBin(cfg.CLI); filepath.IsAbs(bin) {
				dirs = append(dirs, filepath.Dir(bin))
			}
		}
		return dirs
	}
}

func (n *Node) larkCardContexts(ctx context.Context, cfg proto.AssistantLark, calls []larkCall) []larkCardContext {
	out := make([]larkCardContext, len(calls))
	for i, c := range calls {
		if c.CLI {
			continue
		}
		parsed, ok := larkgate.ParseCleanLarkMessage(c)
		if !ok {
			continue
		}
		if _, _, _, ok := larkgate.LarkEffectiveTarget(c, parsed); !ok {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, larkCardContextTimeout)
		meta := larkContextFromGate(callCtx, n, cfg, c)
		if !meta.OK {
			meta = larkContextFromCLI(callCtx, n, cfg, c)
		}
		cancel()
		out[i] = meta
	}
	return out
}

func larkShellOutput(ctx context.Context, script string) []byte {
	cmd := loginShell(ctx, script)
	cmd.WaitDelay = time.Second
	out, _ := cmd.Output()
	return out
}

// Call adapts the node's RPC peer to larkgate.RelayPeer for card-context reads.
func (n *Node) Call(ctx context.Context, method string, in, out any) error {
	if n == nil || n.peer == nil {
		return errors.New("lark relay peer unavailable")
	}
	return n.peer.Call(ctx, method, in, out)
}
