package node

import (
	"context"
	"os"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/proto"
)

// The model and effort a chat of the Codex App runs its next turn with, changed from the phone (#5575) as with the
// App's own picker: the window that owns the chat is asked over the App's bus (codex_desktop.go) to update the thread's
// settings for its next turn (thread-follower-update-thread-settings), so a running turn goes on as it was, and the
// App's picker shows the new model and effort too. The change counts once the window's read-model-settings shows it.
//
// The levels offered are what the chat's model takes on the App's own codex (model/list), as for a thread on an
// app-server (codex_effort.go); the phone's choice is shown until a turn starts after it, whose record then tells.

// codexAppPick is the model and/or effort the phone set for a chat of the Codex App's next turn, and when.
type codexAppPick struct {
	model     string
	modelAt   time.Time
	effort    string
	hasEffort bool
	effortAt  time.Time
}

// codexAppModelsTTL: the App's model list is asked again after this long, in the background (the rows meanwhile offer
// the list kept).
const codexAppModelsTTL = 10 * time.Minute

var codexAppModelLists = struct {
	sync.Mutex
	at     map[string]time.Time
	got    map[string]map[string]codexModelEfforts // home → model → its efforts
	failed map[string]string                       // home → the failure last logged, not logged again on each retry (#9845)
	flight singleflight.Group
}{at: map[string]time.Time{}, got: map[string]map[string]codexModelEfforts{}, failed: map[string]string{}}

// readCodexAppModels asks the codex the App bundles (codexAppCLI) for the models it lists for home, hidden ones too (a
// chat may run one), falling back to <home>/models_cache.json when the CLI is unavailable or empty. A variable: tests
// answer their own.
var readCodexAppModels = func(ctx context.Context, home string) (map[string]codexModelEfforts, error) {
	cli, err := codexAppCLI()
	if err == nil {
		if s, startErr := startCodexStdio(ctx, cli, home, os.TempDir()); startErr == nil {
			defer s.close()
			if got, callErr := readCodexModels(ctx, s.call); callErr == nil && len(got) > 0 {
				return got, nil
			} else if callErr != nil {
				err = callErr
			}
		} else {
			err = startErr
		}
	}
	if cached, ok := readCodexHomeModelEfforts(home); ok {
		return cached, nil
	}
	return nil, err
}

func (n *Node) codexAppModelMeta(home, model string) (codexModelEfforts, bool) {
	codexAppModelLists.Lock()
	at, ok := codexAppModelLists.at[home]
	models := codexAppModelLists.got[home]
	codexAppModelLists.Unlock()
	if !ok || time.Since(at) >= codexAppModelsTTL {
		codexAppModelLists.flight.DoChan(home, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), codexAppSeedWait)
			defer cancel()
			got, err := readCodexAppModels(ctx, home)
			codexAppModelLists.Lock()
			repeated := err != nil && codexAppModelLists.failed[home] == err.Error()
			if err != nil {
				got = models // the list kept, if any; asked again after the TTL
				codexAppModelLists.failed[home] = err.Error()
			} else {
				delete(codexAppModelLists.failed, home)
			}
			codexAppModelLists.Unlock()
			if err != nil && !repeated {
				n.logf("codex app %s: model/list: %v; its chats offer every effort level", home, err)
			}
			codexAppModelLists.Lock()
			codexAppModelLists.at[home], codexAppModelLists.got[home] = time.Now(), got
			codexAppModelLists.Unlock()
			if err == nil && !ok {
				n.notifyCodex() // the rows can offer their models' own levels
			}
			return nil, nil
		})
	}
	if model == "" {
		return codexModelEfforts{}, false
	}
	e, found := models[model]
	return e, found
}

// codexAppEfforts are the levels a chat of the Codex App running model may be set to: the model's on the App's codex,
// else (a model it does not list, a list not read yet or that could not be read) Codex's whole list, as on an
// app-server (codex_effort.go). Empty: the model takes no effort. The list is read in the background, never here: the
// rows are listed again once it comes.
func (n *Node) codexAppEfforts(home, model string) []string {
	if e, found := n.codexAppModelMeta(home, model); found {
		return e.levels
	}
	return codexEffortLevels
}

// codexDesktopEffortRow lets the phone change the model and effort of a chat of the Codex App (setCodexDesktopSettings)
// as on a thread of an app-server (codexEffortRow): capabilities.model, the levels its model takes, which the apps take
// for effort without capabilities.modes (that would offer the permission mode too), and the model / effort its next turn
// runs with — the phone's choice until a turn starts after it, else what the rollout's last turn ran with (m: its meta),
// else what the App's database keeps for the chat (#6501).
func (n *Node) codexDesktopEffortRow(s *proto.Session, src codexSource, m quickMeta) {
	n.codexDesktopEffortRowIn(s, src, m, nil)
}

func (n *Node) codexDesktopEffortRowIn(s *proto.Session, src codexSource, m quickMeta, pass *codexListPass) {
	n.cdxDriver().CodexDesktopEffortRowIn(s, toCdxSource(src), cdxQuickMeta(m), wrapCdxPass(pass))
}

func (n *Node) codexAppPickOf(id string) *codexAppPick {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.modes[id].App; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// codexDesktopModes is session.modes for a chat of the Codex App: its model and effort. Permission modes remain the
// App's to change.
func (n *Node) codexDesktopModes(ctx context.Context, id string, src codexSource, model, mode, effort string) error {
	return n.cdxDriver().CodexDesktopModes(ctx, id, toCdxSource(src), model, mode, effort)
}

func (n *Node) setCodexDesktopEffort(ctx context.Context, id string, src codexSource, effort string) error {
	return n.setCodexDesktopSettings(ctx, id, src, "", effort)
}

// setCodexDesktopSettings sets the model and/or effort of the next turn of a chat of the Codex App, in the App window
// that owns it (the App is asked to open it first, as for a message). It is set once the window reads it back; the
// running turn, if any, goes on with its own.
func (n *Node) setCodexDesktopSettings(ctx context.Context, id string, src codexSource, model, effort string) error {
	return n.cdxDriver().SetCodexDesktopSettings(ctx, id, toCdxSource(src), model, effort)
}
