package node

import (
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/node/machineops"
)

// portSources answers what the port scanner asks of the node: pane ownership,
// foreground processes, argv and shell classification are other owners' facts.
type portSources struct{ n *Node }

func (s portSources) LivePaneIDs() []string {
	var ids []string
	for _, a := range s.n.panes.View().Agents() {
		if a.PaneID != "" {
			ids = append(ids, a.PaneID)
		}
	}
	return ids
}

func (s portSources) PaneProcesses(ctx context.Context, pane string) ([]int, error) {
	return s.n.paneProcesses(ctx, pane)
}

func (s portSources) PanesForPID(pid int) []string          { return s.n.panesOfPID(pid) }
func (s portSources) ProcessArgv(pid int) ([]string, error) { return updateProcessArgv(pid) }
func (s portSources) IsShellCommand(cmd string) bool        { return shellProgram(cmd) }

func init() {
	nodeRequest("port.dial", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		dialer := machineops.NewPortDialer(
			&n.ports, n.streams, &n.links, screenLinksOn, n.screenMedia,
			func(pair string, conn net.Conn) net.Conn {
				if n.inputs != nil {
					return n.inputs.Wrap(pair, conn)
				}
				return conn
			}, awake.watch,
		)
		return dialer.Dial(ctx, raw)
	})
	nodeRequest("port.probe", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return machineops.Probe(ctx, raw, &n.ports)
	})
}

// panesOfPID are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) panesOfPID(pid int) []string { return n.enginePaneRefs(paneEnvOfPID(pid)) }
