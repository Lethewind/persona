package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantskills"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
)

type skillImportHost struct{ n *Node }

var _ localext.SkillImportHost = skillImportHost{}

func (h skillImportHost) PrepareSkillDir(dir string) (string, error) {
	return assistantguest.PreparedDir(h.n.dir, h.n.home, dir)
}

func (h skillImportHost) SkillImporter() *assistantskills.Importer {
	return &h.n.assistantState.skillImports
}

func init() {
	nodeRequest("skills.import", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return localext.ImportSkill(ctx, raw, skillImportHost{n: n})
	})
}
