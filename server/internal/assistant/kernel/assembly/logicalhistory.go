package assembly

import (
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
)

// RegisterLogicalHistory registers the branch and context-detail read routes through the kernel.
func RegisterLogicalHistory(reg *seam.Registry, component *logicalhistory.Component) {
	reg.Register(logicalHistoryModule{component: component})
}

type logicalHistoryModule struct{ component *logicalhistory.Component }

func (m logicalHistoryModule) Name() seam.ModuleName { return seam.NewModuleName("logical-history") }

func (m logicalHistoryModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}
