package recall

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	quoteSliceMost  = 80 // max runes per L0 user original quote slice
	quotesPerEntity = 2  // max L0 user original quote slices per entity/hit
	maxMatchedEnts  = 3  // cap matched entities per recall query
	maxSkeletonOut  = 12 // cap 1-hop skeleton edges per entity
	maxRulesPerEnt  = 8  // cap local rules/decisions attached to an EntityContext
)

// SkeletonEdge is one 1-hop structural relation edge around a matched entity.
type SkeletonEdge struct {
	From      string
	Predicate string
	To        string
	ValidFrom string
}

// EntityContext is the 1-hop expansion of a matched entity (person, project, repo, machine, system):
// its structural skeleton edges, local rules and decisions anchored on it, and up to 2 deduplicated
// L0 user original quote slices (<=80 runes, with date).
type EntityContext struct {
	Name     string
	Type     string
	Skeleton []SkeletonEdge
	Rules    []Hit
	Quotes   []string
}

// sliceSpan addresses a contiguous sub-slice inside a flat backing slice without
// retaining per-key slice headers or pointer-bearing map values.
type sliceSpan struct {
	off uint32
	n   uint32
}

// skeletonIdx caches the 1-hop structural skeleton index of a store.Graph snapshot for O(1) neighbor lookup.
type skeletonIdx struct {
	g          *store.Graph
	rev        uint64
	sealed     bool
	nodes      int
	assertions int
	merges     int
	undone     int
	archived   int
	// byNorm maps graph.NormKey(entity name or alias, including merged-in aliases) to a span inside byNormBuf.
	byNorm    map[string]sliceSpan
	byNormBuf []string
	// neighbors maps resolved node id to a span inside neighborBuf of pre-normalized, deduplicated,
	// non-generic 1-hop neighbor display names sorted ascending by name.
	neighbors   map[string]sliceSpan
	neighborBuf []skeletonNeighbor
	// adj is lazily built on first recall.Expand / recall.Match access so memory.entries serving
	// never retains full directed SkeletonEdge adjacency slices in steady-state RSS.
	adjOnce sync.Once
	adj     map[string]sliceSpan
	adjBuf  []adjEdge
	// nodeNames stores canonical display names for detached skeleton lookups (when g == nil).
	nodeNames map[string]string
}

func (idx *skeletonIdx) byNormIDs(q string) []string {
	if idx == nil || len(idx.byNorm) == 0 {
		return nil
	}
	sp, ok := idx.byNorm[q]
	if !ok || sp.n == 0 {
		return nil
	}
	end := sp.off + sp.n
	return idx.byNormBuf[sp.off:end:end]
}

func (idx *skeletonIdx) neighborsOf(id string) []skeletonNeighbor {
	if idx == nil || len(idx.neighbors) == 0 {
		return nil
	}
	sp, ok := idx.neighbors[id]
	if !ok || sp.n == 0 {
		return nil
	}
	end := sp.off + sp.n
	return idx.neighborBuf[sp.off:end:end]
}

func (idx *skeletonIdx) adjEdges(id string) []adjEdge {
	if idx == nil || id == "" {
		return nil
	}
	idx.adjOnce.Do(func() {
		idx.adj, idx.adjBuf = buildSkeletonAdj(idx.g)
	})
	if len(idx.adj) == 0 {
		return nil
	}
	sp, ok := idx.adj[id]
	if !ok || sp.n == 0 {
		return nil
	}
	end := sp.off + sp.n
	return idx.adjBuf[sp.off:end:end]
}

type skeletonNeighbor struct {
	norm string
	name string
}

type adjEdge struct {
	edge      SkeletonEdge
	otherID   string
	otherName string
}

var skelCache struct {
	mu       sync.RWMutex
	clearGen uint64
	idx      *skeletonIdx
}

var (
	skelGraphCountScans atomic.Int64
	skelIdxBuilds       atomic.Int64
)

// ClearSkeletonCache drops the cached 1-hop skeleton graph index so old *store.Graph snapshots
// become eligible for GC immediately when caches are invalidated.
func ClearSkeletonCache() {
	skelCache.mu.Lock()
	skelCache.clearGen++
	skelCache.idx = nil
	skelCache.mu.Unlock()
}

// SkeletonCacheRetained reports whether skelCache currently holds a cached graph snapshot pointer.
func SkeletonCacheRetained() bool {
	skelCache.mu.RLock()
	retained := skelCache.idx != nil && skelCache.idx.g != nil
	skelCache.mu.RUnlock()
	return retained
}

// SkeletonIndexBuilds returns the monotonic count of 1-hop skeleton index builds.
func SkeletonIndexBuilds() int64 {
	return skelIdxBuilds.Load()
}

// SkeletonGraphCountScans returns the monotonic count of unsealed graph count scans.
func SkeletonGraphCountScans() int64 {
	return skelGraphCountScans.Load()
}

func graphSnapshotCounts(g *store.Graph) (nodes, assertions, merges, undone, archived int) {
	skelGraphCountScans.Add(1)
	nodes = len(g.Nodes)
	assertions = len(g.Assertions)
	merges = len(g.Merges)
	for _, m := range g.Merges {
		if m != nil && m.Undone != "" {
			undone++
		}
	}
	for _, n := range g.Nodes {
		if n != nil && (n.Status == "archived" || n.Status == "not_entity" || n.MergedInto != "") {
			archived++
		}
	}
	for _, a := range g.Assertions {
		if a != nil && a.Status != "active" && a.Status != "candidate" {
			archived++
		}
	}
	return
}

func getSkeletonIdx(st *store.State) *skeletonIdx {
	if st == nil {
		return nil
	}
	if st.Graph == nil {
		if pre, ok := st.GraphSkeleton().(*SkeletonLookup); ok && pre != nil {
			return pre.idx
		}
		return nil
	}
	g := st.Graph
	rev, sealed := g.SnapshotToken()
	if sealed {
		nNodes, nAsserts, nMerges := len(g.Nodes), len(g.Assertions), len(g.Merges)
		skelCache.mu.RLock()
		if skelCache.idx != nil && skelCache.idx.g == g &&
			skelCache.idx.sealed && skelCache.idx.rev == rev &&
			skelCache.idx.nodes == nNodes && skelCache.idx.assertions == nAsserts &&
			skelCache.idx.merges == nMerges {
			idx := skelCache.idx
			skelCache.mu.RUnlock()
			return idx
		}
		startGen := skelCache.clearGen
		skelCache.mu.RUnlock()

		skelIdxBuilds.Add(1)
		idx := buildSkeletonIdx(g, rev, true, nNodes, nAsserts, nMerges, 0, 0)
		skelCache.mu.Lock()
		if skelCache.clearGen != startGen {
			skelCache.mu.Unlock()
			return idx
		}
		if skelCache.idx != nil && skelCache.idx.g == g &&
			skelCache.idx.sealed && skelCache.idx.rev == rev &&
			skelCache.idx.nodes == nNodes && skelCache.idx.assertions == nAsserts &&
			skelCache.idx.merges == nMerges {
			existing := skelCache.idx
			skelCache.mu.Unlock()
			return existing
		}
		skelCache.idx = idx
		skelCache.mu.Unlock()
		return idx
	}

	nNodes, nAsserts, nMerges, nUndone, nArch := graphSnapshotCounts(g)
	skelCache.mu.RLock()
	if skelCache.idx != nil && skelCache.idx.g == g &&
		!skelCache.idx.sealed && skelCache.idx.rev == rev &&
		skelCache.idx.nodes == nNodes && skelCache.idx.assertions == nAsserts &&
		skelCache.idx.merges == nMerges && skelCache.idx.undone == nUndone &&
		skelCache.idx.archived == nArch {
		idx := skelCache.idx
		skelCache.mu.RUnlock()
		return idx
	}
	startGen := skelCache.clearGen
	skelCache.mu.RUnlock()

	skelIdxBuilds.Add(1)
	idx := buildSkeletonIdx(g, rev, false, nNodes, nAsserts, nMerges, nUndone, nArch)
	skelCache.mu.Lock()
	if skelCache.clearGen != startGen {
		skelCache.mu.Unlock()
		return idx
	}
	if skelCache.idx != nil && skelCache.idx.g == g &&
		!skelCache.idx.sealed && skelCache.idx.rev == rev &&
		skelCache.idx.nodes == nNodes && skelCache.idx.assertions == nAsserts &&
		skelCache.idx.merges == nMerges && skelCache.idx.undone == nUndone &&
		skelCache.idx.archived == nArch {
		existing := skelCache.idx
		skelCache.mu.Unlock()
		return existing
	}
	skelCache.idx = idx
	skelCache.mu.Unlock()
	return idx
}

func isActiveGraphNode(n *store.Node) bool {
	if n == nil || n.MergedInto != "" || n.Status == "not_entity" || n.Status == "archived" {
		return false
	}
	return !graph.IsDisallowedNodeType(n.Type)
}

func buildSkeletonIdx(g *store.Graph, rev uint64, sealed bool, nNodes, nAsserts, nMerges, nUndone, nArch int) *skeletonIdx {
	idx := &skeletonIdx{
		g:          g,
		rev:        rev,
		sealed:     sealed,
		nodes:      nNodes,
		assertions: nAsserts,
		merges:     nMerges,
		undone:     nUndone,
		archived:   nArch,
	}
	byNormTmp := make(map[string][]string)
	addName := func(name, typ, id string) {
		q := graph.NormKey(name, typ)
		if utf8.RuneCountInString(q) < 2 {
			return
		}
		if !slices.Contains(byNormTmp[q], id) {
			byNormTmp[q] = append(byNormTmp[q], id)
		}
	}
	for id, n := range g.Nodes {
		if n == nil || n.Status == "not_entity" || n.Status == "archived" || id == "me" {
			continue
		}
		rootID := g.Resolve(id)
		root := g.Nodes[rootID]
		if rootID == "me" || !isActiveGraphNode(root) {
			continue
		}
		addName(n.Name, root.Type, rootID)
		for _, a := range n.Aliases {
			addName(a.Name, root.Type, rootID)
		}
	}
	if len(byNormTmp) > 0 {
		totalByNorm := 0
		for _, ids := range byNormTmp {
			totalByNorm += len(ids)
		}
		idx.byNorm = make(map[string]sliceSpan, len(byNormTmp))
		idx.byNormBuf = make([]string, 0, totalByNorm)
		for q, ids := range byNormTmp {
			if len(ids) > 1 {
				sort.Strings(ids)
			}
			off := uint32(len(idx.byNormBuf))
			idx.byNormBuf = append(idx.byNormBuf, ids...)
			idx.byNorm[q] = sliceSpan{off: off, n: uint32(len(ids))}
		}
	}
	nodeNames := make(map[string]string, len(g.Nodes))
	nodeName := func(id string) string {
		if name, ok := nodeNames[id]; ok {
			return name
		}
		name := graphNodeName(g, id)
		nodeNames[id] = name
		return name
	}
	normByName := make(map[string]string, len(g.Nodes))
	normName := func(name string) string {
		if oq, ok := normByName[name]; ok {
			return oq
		}
		oq := graph.NormKey(name, "")
		normByName[name] = oq
		return oq
	}
	var nbBest map[string]map[string]string
	addNeighbor := func(id, otherName string) {
		if otherName == "" || otherName == "用户" {
			return
		}
		oq := normName(otherName)
		if oq == "" || isGenericOrHexEntity(oq) {
			return
		}
		if nbBest == nil {
			nbBest = make(map[string]map[string]string)
		}
		best := nbBest[id]
		if best == nil {
			best = make(map[string]string, 4)
			nbBest[id] = best
		}
		if prev, ok := best[oq]; !ok || otherName < prev {
			best[oq] = otherName
		}
	}
	for _, a := range g.Assertions {
		if a == nil || (a.Status != "active" && a.Status != "candidate") {
			continue
		}
		p := strings.ToLower(strings.TrimSpace(a.P))
		if graph.IsStoppedPredicate(p) || !entry.IsSkeletonPredicate(p) {
			continue
		}
		sid, oid := g.Resolve(a.S), g.Resolve(a.O)
		if sid == "" || oid == "" || sid == oid || sid == "me" || oid == "me" {
			continue
		}
		if !isActiveGraphNode(g.Nodes[sid]) || !isActiveGraphNode(g.Nodes[oid]) {
			continue
		}
		sn, on := nodeName(sid), nodeName(oid)
		if sn == "" || on == "" {
			continue
		}
		if p == "collaborates_with" && (isSelfEndpoint(sn) || isSelfEndpoint(on)) {
			continue
		}
		addNeighbor(sid, on)
		addNeighbor(oid, sn)
	}
	if len(nbBest) > 0 {
		totalNb := 0
		for _, best := range nbBest {
			totalNb += len(best)
		}
		idx.neighbors = make(map[string]sliceSpan, len(nbBest))
		idx.neighborBuf = make([]skeletonNeighbor, 0, totalNb)
		for id, best := range nbBest {
			off := uint32(len(idx.neighborBuf))
			for nq, name := range best {
				idx.neighborBuf = append(idx.neighborBuf, skeletonNeighbor{norm: nq, name: name})
			}
			sub := idx.neighborBuf[off:]
			sort.Slice(sub, func(i, j int) bool {
				if sub[i].name != sub[j].name {
					return sub[i].name < sub[j].name
				}
				return sub[i].norm < sub[j].norm
			})
			idx.neighbors[id] = sliceSpan{off: off, n: uint32(len(sub))}
		}
	}
	return idx
}

func buildSkeletonAdj(g *store.Graph) (map[string]sliceSpan, []adjEdge) {
	if g == nil || len(g.Assertions) == 0 {
		return nil, nil
	}
	assertionIDs := make([]string, 0, len(g.Assertions))
	for aid := range g.Assertions {
		assertionIDs = append(assertionIDs, aid)
	}
	sort.Strings(assertionIDs)
	adjTmp := make(map[string][]adjEdge)
	seenUndirected := make(map[string]bool)
	for _, aid := range assertionIDs {
		a := g.Assertions[aid]
		if a == nil || (a.Status != "active" && a.Status != "candidate") {
			continue
		}
		p := strings.ToLower(strings.TrimSpace(a.P))
		if graph.IsStoppedPredicate(p) || !entry.IsSkeletonPredicate(p) {
			continue
		}
		sid, oid := g.Resolve(a.S), g.Resolve(a.O)
		if sid == "" || oid == "" || sid == oid {
			continue
		}
		if sid != "me" && !isActiveGraphNode(g.Nodes[sid]) {
			continue
		}
		if oid != "me" && !isActiveGraphNode(g.Nodes[oid]) {
			continue
		}
		if p == "collaborates_with" {
			if sid == "me" || oid == "me" {
				continue
			}
			u, v := sid, oid
			if u > v {
				u, v = v, u
			}
			uk := u + "\x00" + v
			if seenUndirected[uk] {
				continue
			}
			seenUndirected[uk] = true
			sid, oid = u, v
		}
		sn, on := graphNodeName(g, sid), graphNodeName(g, oid)
		if sn == "" || on == "" {
			continue
		}
		if p == "collaborates_with" && (isSelfEndpoint(sn) || isSelfEndpoint(on)) {
			continue
		}
		se := SkeletonEdge{From: sn, Predicate: p, To: on, ValidFrom: a.ValidFrom}
		if sid != "me" {
			adjTmp[sid] = append(adjTmp[sid], adjEdge{edge: se, otherID: oid, otherName: on})
		}
		if oid != "me" {
			adjTmp[oid] = append(adjTmp[oid], adjEdge{edge: se, otherID: sid, otherName: sn})
		}
	}
	if len(adjTmp) == 0 {
		return nil, nil
	}
	totalAdj := 0
	for _, edges := range adjTmp {
		totalAdj += len(edges)
	}
	adj := make(map[string]sliceSpan, len(adjTmp))
	adjBuf := make([]adjEdge, 0, totalAdj)
	for id, edges := range adjTmp {
		off := uint32(len(adjBuf))
		adjBuf = append(adjBuf, edges...)
		sub := adjBuf[off:]
		sort.Slice(sub, func(i, j int) bool {
			ai, aj := sub[i], sub[j]
			if ai.edge.ValidFrom != aj.edge.ValidFrom {
				return ai.edge.ValidFrom > aj.edge.ValidFrom
			}
			if ai.edge.Predicate != aj.edge.Predicate {
				return ai.edge.Predicate < aj.edge.Predicate
			}
			if ai.otherName != aj.otherName {
				return ai.otherName < aj.otherName
			}
			return ai.otherID < aj.otherID
		})
		adj[id] = sliceSpan{off: off, n: uint32(len(sub))}
	}
	return adj, adjBuf
}

func graphNodeName(g *store.Graph, id string) string {
	if id == "me" {
		return "用户"
	}
	if g == nil {
		return ""
	}
	if n := g.Nodes[id]; n != nil {
		if clean := graph.CanonicalName(n.Name, n.Type); clean != "" {
			return clean
		}
	}
	return ""
}

func (idx *skeletonIdx) nodeName(id string) string {
	if idx == nil {
		return ""
	}
	if id == "me" {
		return "用户"
	}
	if idx.g != nil {
		return graphNodeName(idx.g, id)
	}
	return idx.nodeNames[id]
}

// SkeletonLookup holds a snapshot-scoped handle to the resolved 1-hop skeleton index so batch
// callers (such as a single memory.entries page loop) resolve getSkeletonIdx at most once per page.
type SkeletonLookup struct {
	idx *skeletonIdx
}

// NewSkeletonLookup resolves and pins the 1-hop skeleton index for st once.
func NewSkeletonLookup(st *store.State) *SkeletonLookup {
	idx := getSkeletonIdx(st)
	if idx == nil {
		return nil
	}
	return &SkeletonLookup{idx: idx}
}

// NewDetachedSkeletonLookup builds a standalone 1-hop skeleton index from g without retaining any
// pointer back to g, so the raw *store.Graph node/assertion maps can be released and garbage-collected.
func NewDetachedSkeletonLookup(g *store.Graph) *SkeletonLookup {
	if g == nil || (len(g.Nodes) == 0 && len(g.Assertions) == 0) {
		return nil
	}
	idx := buildSkeletonIdx(g, 0, true, len(g.Nodes), len(g.Assertions), len(g.Merges), 0, 0)
	// Prebuild 1-hop adjacency edges and canonical node display names while g is still available
	// so expandEntities, namesWithSkeleton, and cleanEntityRef work identically after g is released.
	idx.adjOnce.Do(func() {
		idx.adj, idx.adjBuf = buildSkeletonAdj(g)
	})
	if len(g.Nodes) > 0 {
		names := make(map[string]string, len(g.Nodes))
		for id := range g.Nodes {
			if cn := graphNodeName(g, id); cn != "" {
				names[id] = cn
			}
		}
		if len(names) > 0 {
			idx.nodeNames = names
		}
	}
	idx.g = nil
	return &SkeletonLookup{idx: idx}
}

// Neighbors returns up to limit distinct 1-hop structural skeleton neighbor display names
// for entityNames, matching SkeletonNeighbors without re-validating st.Graph.
func (l *SkeletonLookup) Neighbors(entityNames []string, limit int) []string {
	if l == nil || l.idx == nil || limit <= 0 || len(entityNames) == 0 {
		return nil
	}
	return skeletonNeighborsFromIdx(l.idx, entityNames, limit)
}

// SkeletonNeighbors returns up to limit distinct 1-hop structural skeleton neighbor display names
// for the given entity names using st.Graph, sorted lexicographically before truncation for full determinism.
// Used by memsrc.Subjects to index entity-anchored rules.
func SkeletonNeighbors(st *store.State, entityNames []string, limit int) []string {
	if limit <= 0 || len(entityNames) == 0 {
		return nil
	}
	idx := getSkeletonIdx(st)
	if idx == nil {
		return nil
	}
	return skeletonNeighborsFromIdx(idx, entityNames, limit)
}

func skeletonNeighborsFromIdx(idx *skeletonIdx, entityNames []string, limit int) []string {
	var normBuf [8]string
	var norms []string
	if len(entityNames) <= len(normBuf) {
		norms = normBuf[:len(entityNames)]
	} else {
		norms = make([]string, len(entityNames))
	}
	var matchedIDBuf [4]string
	matchedIDs := matchedIDBuf[:0]
	for i, name := range entityNames {
		q := graph.NormKey(name, "")
		norms[i] = q
		if q == "" || isGenericOrHexEntity(q) {
			continue
		}
		ids := idx.byNormIDs(q)
		if len(ids) == 0 {
			continue
		}
		for _, id := range ids {
			if len(idx.neighborsOf(id)) == 0 {
				continue
			}
			if !slices.Contains(matchedIDs, id) {
				matchedIDs = append(matchedIDs, id)
			}
		}
	}
	if len(matchedIDs) == 0 {
		return nil
	}
	var selfNormSet map[string]bool
	if len(norms) > len(normBuf) {
		selfNormSet = make(map[string]bool, len(norms))
		for _, sq := range norms {
			if sq != "" {
				selfNormSet[sq] = true
			}
		}
	}
	isSelfNorm := func(oq string) bool {
		if selfNormSet != nil {
			return selfNormSet[oq]
		}
		for _, sq := range norms {
			if sq == oq {
				return true
			}
		}
		return false
	}
	// Single matched node fast path: idx.neighborsOf(id) is pre-deduplicated by
	// normalized key and sorted ascending by display name.
	if len(matchedIDs) == 1 {
		nbs := idx.neighborsOf(matchedIDs[0])
		var out []string
		for _, nb := range nbs {
			if isSelfNorm(nb.norm) {
				continue
			}
			if out == nil {
				out = make([]string, 0, min(limit, len(nbs)))
			}
			out = append(out, nb.name)
			if len(out) == limit {
				break
			}
		}
		return out
	}
	var seen map[string]string
	for _, id := range matchedIDs {
		for _, nb := range idx.neighborsOf(id) {
			if isSelfNorm(nb.norm) {
				continue
			}
			if seen == nil {
				seen = make(map[string]string, min(limit*2, 16))
			}
			if prev, ok := seen[nb.norm]; !ok || nb.name < prev {
				seen[nb.norm] = nb.name
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// matchedEntity is one entity matched by a recall query.
type matchedEntity struct {
	name   string
	typ    string
	nodeID string
	norms  map[string]bool // graph.NormKey of canonical name & aliases (including merged-in aliases)
	exact  bool
}

// genericEntityStop lists generic common nouns, pronouns, broad roles, and short ASCII tokens that must never trigger
// 1-hop entity expansion (prevents false fan-out from "记忆插件", "self", "用户", pronouns, or hex IDs).
var genericEntityStop = map[string]bool{
	// Generic Chinese nouns, pronouns, and roles.
	"文档": true, "系统": true, "模型": true, "任务": true, "测试": true, "配置": true, "工具": true,
	"方案": true, "项目": true, "用户": true, "助手": true, "实验": true, "报告": true, "笔记": true,
	"推送": true, "代码": true, "文件": true, "目录": true, "接口": true, "服务": true, "机器": true,
	"自己": true, "本人": true, "我们": true, "你们": true, "他们": true, "她们": true, "它们": true,
	"大家": true, "别人": true, "他人": true, "对方": true, "某人": true, "有人": true, "同事": true,
	"同学": true, "朋友": true, "家人": true, "领导": true, "老板": true, "主管": true, "经理": true,
	"客户": true, "团队": true, "小组": true, "部门": true, "公司": true, "组织": true, "个人": true,
	"记忆插件": true, "插件": true, "扩展": true, "记忆": true, "知识库": true, "画像": true, "个人画像": true,
	"人物画像": true, "账本": true, "规则": true, "规矩": true, "原则": true, "契约": true, "护栏": true,
	"边界": true, "待办": true, "会议": true, "会议纪要": true, "纪要": true, "邮件": true, "消息": true,
	"群聊": true, "私聊": true, "对话": true, "会话": true, "聊天": true, "记录": true, "日志": true,
	"录音": true, "摘要": true, "汇总": true, "总览": true, "周报": true, "月报": true, "计划": true,
	"目标": true, "需求": true, "问题": true, "缺陷": true, "故障": true, "变更": true, "发布": true,
	"部署": true, "升级": true, "回滚": true, "门禁": true, "脚本": true, "命令": true, "终端": true,
	"环境": true, "主机": true, "节点": true, "服务器": true, "数据库": true, "仓库": true, "分支": true,
	"提交": true, "代码库": true, "平台": true, "应用": true, "程序": true, "软件": true, "页面": true,
	"界面": true, "入口": true, "出口": true, "通道": true, "场景": true, "工作": true, "生活": true,
	"日常": true, "全部": true, "其他": true, "默认": true, "通用": true, "全局": true, "本地": true,
	"线上": true, "测试环境": true,
	// Generic English nouns, pronouns, and roles.
	"launch": true, "push": true, "status": true, "config": true, "agent": true, "task": true,
	"test": true, "doc": true, "docs": true, "file": true, "code": true, "repo": true,
	"prompt": true, "session": true, "review": true, "model": true, "user": true, "system": true,
	"self": true, "me": true, "myself": true, "owner": true, "assistant": true, "bot": true,
	"team": true, "group": true, "company": true, "client": true, "customer": true, "manager": true,
	"lead": true, "boss": true, "colleague": true, "partner": true, "friend": true, "family": true,
	"person": true, "people": true, "someone": true, "anyone": true, "everyone": true,
	"they": true, "them": true, "him": true, "her": true, "this": true, "that": true,
	"none": true, "null": true, "unknown": true, "other": true, "default": true, "general": true,
	"global": true, "main": true, "root": true, "home": true, "local": true, "prod": true,
	"staging": true, "dev": true, "work": true, "life": true, "data": true, "info": true,
	"note": true, "notes": true, "memory": true, "plugin": true, "extension": true, "tool": true,
	"tools": true, "script": true, "scripts": true, "chat": true, "chats": true, "mail": true,
	"email": true, "meeting": true, "call": true, "issue": true, "issues": true, "pull": true,
	"branch": true, "commit": true, "build": true, "deploy": true, "release": true, "update": true,
	"check": true, "fix": true, "bug": true, "error": true, "log": true, "logs": true,
	"plan": true, "goal": true, "rule": true, "rules": true, "policy": true, "profile": true,
	"portrait": true, "summary": true, "overview": true, "context": true, "history": true,
	"record": true, "entry": true, "entries": true, "item": true, "items": true, "page": true,
	"view": true, "list": true, "table": true, "field": true, "key": true, "value": true,
	"name": true, "title": true, "type": true, "kind": true, "level": true, "mode": true,
	"state": true, "event": true, "time": true, "date": true, "today": true, "week": true,
	"month": true, "year": true,
}

// isHexOrIDToken reports whether normalized token nq is a pure numeric string, a pure hexadecimal hash/ID token,
// or an internal prefixed ID (which must never trigger 1-hop graph expansion).
func isHexOrIDToken(nq string) bool {
	if nq == "" {
		return false
	}
	allDigits := true
	allHex := true
	hasDigit := false
	for i := 0; i < len(nq); i++ {
		c := nq[i]
		isDig := c >= '0' && c <= '9'
		isHexAlpha := c >= 'a' && c <= 'f'
		if !isDig {
			allDigits = false
		}
		if isDig {
			hasDigit = true
		}
		if !isDig && !isHexAlpha {
			allHex = false
			break
		}
	}
	if allDigits {
		return true
	}
	if allHex && ((len(nq) >= 4 && hasDigit) || len(nq) >= 8) {
		return true
	}
	for _, pref := range []string{"todo", "ses", "msg", "omt", "ovpattern", "ovprofile"} {
		if rest, ok := strings.CutPrefix(nq, pref); ok && len(rest) >= 6 && isHexOrIDToken(rest) {
			return true
		}
	}
	return false
}

// isGenericOrHexEntity reports whether nq is a generic noun, pronoun, role, or hex/ID token that must never
// trigger or bridge 1-hop entity graph expansion.
func isGenericOrHexEntity(nq string) bool {
	if nq == "" || utf8.RuneCountInString(nq) < 2 {
		return true
	}
	if genericEntityStop[nq] || isHexOrIDToken(nq) {
		return true
	}
	return entry.IsGenericPersonName(nq)
}

func isPureASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func matchEntities(st *store.State, qq string, words []string) []matchedEntity {
	var cands []matchedEntity
	seen := map[string]bool{}
	matches := func(nq string) (ok, exact bool) {
		if isGenericOrHexEntity(nq) {
			return false, false
		}
		if isPureASCII(nq) {
			if len(nq) < 3 {
				return false, false
			}
			// Pure ASCII entity names require exact or whole-token match so "st" never matches "datastore"
			// and "launch" never matches "launcher".
			if nq == qq || slices.Contains(words, nq) {
				return true, true
			}
			return false, false
		}
		if nq == qq || slices.Contains(words, nq) {
			return true, true
		}
		if strings.Contains(qq, nq) {
			return true, false
		}
		return false, false
	}

	if st.Graph != nil {
		// Collect all surface names (including names/aliases from nodes merged into each canonical root).
		allNames := map[string][]string{}
		var ids []string
		for id, n := range st.Graph.Nodes {
			if n == nil || n.Status == "not_entity" || n.Status == "archived" || id == "me" {
				continue
			}
			rootID := st.Graph.Resolve(id)
			root := st.Graph.Nodes[rootID]
			if rootID == "me" || !isActiveGraphNode(root) {
				continue
			}
			if id == rootID {
				ids = append(ids, id)
			}
			allNames[rootID] = append(allNames[rootID], n.Name)
			for _, a := range n.Aliases {
				allNames[rootID] = append(allNames[rootID], a.Name)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			n := st.Graph.Nodes[id]
			canon := graph.CanonicalName(n.Name, n.Type)
			if canon == "" {
				continue
			}
			ok, exact := matches(norm.Q(canon))
			if !ok {
				for _, raw := range allNames[id] {
					if aok, aex := matches(graph.NormKey(raw, n.Type)); aok {
						ok, exact = true, exact || aex
						break
					}
				}
			}
			if !ok {
				continue
			}
			key := norm.Q(canon)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			ns := map[string]bool{key: true}
			for _, raw := range allNames[id] {
				if aq := graph.NormKey(raw, n.Type); utf8.RuneCountInString(aq) >= 2 {
					ns[aq] = true
				}
			}
			cands = append(cands, matchedEntity{name: canon, typ: n.Type, nodeID: id, norms: ns, exact: exact})
		}
	} else if gh := st.GraphHotIndex(); gh != nil && len(gh.GraphEntities) > 0 {
		for _, ge := range gh.GraphEntities {
			canon := graph.CanonicalName(ge.Name, ge.Type)
			if canon == "" {
				continue
			}
			ok, exact := matches(norm.Q(canon))
			if !ok {
				for _, raw := range ge.AllNames {
					if aok, aex := matches(graph.NormKey(raw, ge.Type)); aok {
						ok, exact = true, exact || aex
						break
					}
				}
			}
			if !ok {
				continue
			}
			key := norm.Q(canon)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			ns := map[string]bool{key: true}
			for _, raw := range ge.AllNames {
				if aq := graph.NormKey(raw, ge.Type); utf8.RuneCountInString(aq) >= 2 {
					ns[aq] = true
				}
			}
			cands = append(cands, matchedEntity{name: canon, typ: ge.Type, nodeID: ge.NodeID, norms: ns, exact: exact})
		}
	}

	var contactKeys []string
	for k := range st.Contacts {
		contactKeys = append(contactKeys, k)
	}
	sort.Strings(contactKeys)
	for _, k := range contactKeys {
		ct := st.Contacts[k]
		if ct == nil || ct.Manual == "removed" {
			continue
		}
		cn := graph.CanonicalName(ct.Name, "person")
		if cn == "" || entry.IsGenericPersonName(cn) {
			continue
		}
		nq := norm.Q(cn)
		if seen[nq] {
			continue
		}
		ok, exact := matches(nq)
		if !ok {
			for _, alias := range ct.Aliases {
				if aok, aex := matches(graph.NormKey(alias, "person")); aok {
					ok, exact = true, exact || aex
					break
				}
			}
		}
		if ok {
			seen[nq] = true
			ns := map[string]bool{nq: true}
			for _, alias := range ct.Aliases {
				if aq := graph.NormKey(alias, "person"); !isGenericOrHexEntity(aq) {
					ns[aq] = true
				}
			}
			cands = append(cands, matchedEntity{name: cn, typ: "person", norms: ns, exact: exact})
		}
	}

	// Fallback: match entity names declared on usable entries (e.g. when Graph has no node yet).
	if len(cands) == 0 {
		var eids []string
		for id := range st.Entries {
			eids = append(eids, id)
		}
		sort.Strings(eids)
		for _, id := range eids {
			e := st.Entries[id]
			for _, raw := range names(st, e) {
				nq := graph.NormKey(raw, "")
				if seen[nq] {
					continue
				}
				if ok, exact := matches(nq); ok {
					seen[nq] = true
					cands = append(cands, matchedEntity{name: graph.CanonicalName(raw, ""), norms: map[string]bool{nq: true}, exact: exact})
				}
			}
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].exact != cands[j].exact {
			return cands[i].exact
		}
		li, lj := utf8.RuneCountInString(cands[i].name), utf8.RuneCountInString(cands[j].name)
		if li != lj {
			return li > lj
		}
		if (cands[i].nodeID != "") != (cands[j].nodeID != "") {
			return cands[i].nodeID != ""
		}
		return cands[i].name < cands[j].name
	})
	if len(cands) > maxMatchedEnts {
		cands = cands[:maxMatchedEnts]
	}
	return cands
}

// expandEntities builds 1-hop EntityContexts and returns 1-hop neighbor candidate entries for Search.
func expandEntities(st *store.State, q Query, qq string, words []string, today string) ([]EntityContext, map[string]hopCand) {
	matched := matchEntities(st, qq, words)
	if len(matched) == 0 {
		return nil, nil
	}
	idx := getSkeletonIdx(st)
	var contexts []EntityContext
	hopCands := map[string]hopCand{}

	for _, ent := range matched {
		ec := EntityContext{Name: ent.name, Type: ent.typ}
		edgeSeen := map[string]bool{}
		neighbors := map[string]string{} // norm.Q(neighbor) -> display name

		addEdge := func(se SkeletonEdge, otherName string) {
			u, v := norm.Q(se.From), norm.Q(se.To)
			key := u + "|" + se.Predicate + "|" + v
			if se.Predicate == "collaborates_with" && u > v {
				key = v + "|" + se.Predicate + "|" + u
			}
			if edgeSeen[key] || len(ec.Skeleton) >= maxSkeletonOut {
				return
			}
			edgeSeen[key] = true
			ec.Skeleton = append(ec.Skeleton, se)
			if otherName != "" && otherName != "用户" {
				if oq := norm.Q(otherName); !isGenericOrHexEntity(oq) && !ent.norms[oq] {
					neighbors[oq] = otherName
				}
			}
		}

		// 1. Structural skeleton edges from st.Graph.
		// Prune incoming depends_on fan-in edges when a shared hub (e.g. a gateway service) has >2 dependents so
		// unrelated upstream projects do not flood the entity context.
		if idx != nil && ent.nodeID != "" {
			edges := idx.adjEdges(ent.nodeID)
			inDeps := 0
			for _, ae := range edges {
				if ae.edge.Predicate == "depends_on" && ent.norms[norm.Q(ae.edge.To)] && !ent.norms[norm.Q(ae.edge.From)] {
					inDeps++
				}
			}
			for _, ae := range edges {
				if inDeps > 2 && ae.edge.Predicate == "depends_on" && ent.norms[norm.Q(ae.edge.To)] && !ent.norms[norm.Q(ae.edge.From)] {
					continue
				}
				addEdge(ae.edge, ae.otherName)
			}
		}

		// 2. Structural skeleton edges & local rules / ops_runbooks anchored on ent from st.Entries.
		var ruleEntries []*entry.Entry
		for _, e := range st.Entries {
			if !usable(st, e, q, today) {
				continue
			}
			// World skeleton edges mentioning ent (excluding weak self-collaboration noise).
			if e.Facet == entry.World && !graph.IsStoppedPredicate(e.Predicate) && entry.IsSkeletonPredicate(e.Predicate) && entryMatchesEntity(st, e, ent.norms) {
				sn := cleanEntityRef(st, e.Subject)
				tn := cleanEntityRef(st, e.Target)
				if sn != "" && tn != "" {
					pred := strings.ToLower(strings.TrimSpace(e.Predicate))
					if pred == "collaborates_with" && (isSelfEndpoint(sn) || isSelfEndpoint(tn)) {
						goto checkAnchoredRule
					}
					other := tn
					if ent.norms[norm.Q(tn)] {
						other = sn
					}
					addEdge(SkeletonEdge{
						From:      sn,
						Predicate: pred,
						To:        tn,
						ValidFrom: firstNonEmptyStr(e.ValidFrom, e.Last),
					}, other)
				}
			}
		checkAnchoredRule:
			if len(q.Facets) > 0 && !slices.Contains(q.Facets, e.Facet) {
				continue
			}
			if isAnchoredRuleOrDecisionWithState(st, e) && entryMatchesEntity(st, e, ent.norms) {
				ruleEntries = append(ruleEntries, e)
			}
		}

		sort.SliceStable(ruleEntries, func(i, j int) bool {
			wi, wj := entryRankWeight(st, ruleEntries[i], today), entryRankWeight(st, ruleEntries[j], today)
			if wi != wj {
				return wi > wj
			}
			if ruleEntries[i].Last != ruleEntries[j].Last {
				return ruleEntries[i].Last > ruleEntries[j].Last
			}
			return ruleEntries[i].ID < ruleEntries[j].ID
		})

		quoteSeen := map[string]bool{}
		for _, e := range ruleEntries {
			qs := UserQuotesWith(st, e, quotesPerEntity)
			for _, qsItem := range qs {
				if len(ec.Quotes) >= quotesPerEntity {
					break
				}
				qk := norm.Q(qsItem)
				if !quoteSeen[qk] {
					quoteSeen[qk] = true
					ec.Quotes = append(ec.Quotes, qsItem)
				}
			}
			if len(ec.Rules) < maxRulesPerEnt {
				ruleText := strings.Join(strings.Fields(Line(e)), " ")
				nearDup := false
				for _, prev := range ec.Rules {
					if prev.Text == ruleText || norm.Jaccard(prev.Text, ruleText) >= recallNearDupJaccard {
						nearDup = true
						break
					}
				}
				if nearDup {
					continue
				}
				ec.Rules = append(ec.Rules, Hit{
					ID:     e.ID,
					Facet:  e.Facet,
					Status: e.Status,
					Last:   e.Last,
					Kinds:  e.Kinds,
					Text:   ruleText,
					Cats:   e.Cats(),
					Quotes: qs,
				})
			}
		}

		// 3. 1-hop neighbor rules/decisions: entries anchored on a 1-hop structural neighbor of ent.
		if len(neighbors) > 0 {
			for _, e := range st.Entries {
				if !usable(st, e, q, today) {
					continue
				}
				if len(q.Facets) > 0 && !slices.Contains(q.Facets, e.Facet) {
					continue
				}
				if !isAnchoredRuleOrDecisionWithState(st, e) && !(e.Facet == entry.World && !graph.IsStoppedPredicate(e.Predicate) && entry.IsSkeletonPredicate(e.Predicate)) {
					continue
				}
				if nbName := entryMatchesNeighbor(st, e, neighbors); nbName != "" {
					w := statusWeight[e.Status]
					if e.Pinned {
						w = 1
					}
					if today != "" {
						w *= entry.OpsRunbookWeight(e, today)
					}
					sc := 0.55 * w
					if old, ok := hopCands[e.ID]; !ok || sc > old.score {
						hopCands[e.ID] = hopCand{e: e, score: sc, via: ent.name + "→" + nbName}
					}
				}
			}
		}

		if len(ec.Skeleton) > 0 || len(ec.Rules) > 0 {
			contexts = append(contexts, ec)
		}
	}
	return contexts, hopCands
}

type hopCand struct {
	e     *entry.Entry
	score float64
	via   string
}

func isAnchoredRuleOrDecision(e *entry.Entry) bool {
	return isAnchoredRuleOrDecisionWithState(nil, e)
}

func isAnchoredRuleOrDecisionWithState(st *store.State, e *entry.Entry) bool {
	if e == nil || isUnverifiedReportedCandidateWithState(st, e) {
		return false
	}
	if entry.IsOpsRunbookEntry(e) {
		return true
	}
	switch e.Facet {
	case entry.Interaction, entry.Tools, entry.Judgement, entry.Workflow:
		return true
	case entry.World:
		t := strings.ToLower(strings.TrimSpace(e.Type))
		p := strings.ToLower(strings.TrimSpace(e.Predicate))
		return t == "decision" || t == "decided" || t == "committed" || p == "decided" || p == "decides" || p == "committed" || e.Commitment != nil
	}
	return false
}

func entryRankWeight(st *store.State, e *entry.Entry, today string) int {
	w := st.EntryScore(e)
	if e.Pinned {
		w += 100
	}
	if e.Status == entry.Stable {
		w += 20
	}
	if entry.IsOpsRunbookEntry(e) && today != "" {
		mult := entry.OpsRunbookWeight(e, today)
		if mult >= 1.0 {
			w += 15
		} else if mult <= 0.25 {
			w -= 40
		} else {
			w -= 20
		}
	}
	return w
}

func entryMatchesEntity(st *store.State, e *entry.Entry, norms map[string]bool) bool {
	for _, n := range entryEntityNames(st, e) {
		if norms[graph.NormKey(n, "")] {
			return true
		}
	}
	return false
}

func entryMatchesNeighbor(st *store.State, e *entry.Entry, neighbors map[string]string) string {
	for _, n := range entryEntityNames(st, e) {
		if nb, ok := neighbors[graph.NormKey(n, "")]; ok {
			return nb
		}
	}
	return ""
}

func entryEntityNames(st *store.State, e *entry.Entry) []string {
	ns := names(st, e)
	if o := graph.CanonicalName(e.Impact.Object, ""); o != "" {
		ns = append(ns, o)
	}
	return ns
}

func cleanEntityRef(st *store.State, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(raw), "person:") && st != nil {
		if k := st.Contacts[raw]; k != nil && k.Manual != "removed" && k.Name != "" {
			raw = k.Name
		}
	}
	clean := graph.CanonicalName(raw, "")
	if idx := getSkeletonIdx(st); idx != nil && clean != "" {
		if ids := idx.byNormIDs(norm.Q(clean)); len(ids) == 1 {
			if cn := idx.nodeName(ids[0]); cn != "" {
				return cn
			}
		}
	}
	return clean
}

func firstNonEmptyStr(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// UserQuotes extracts up to limit deduplicated L0 user-authored original quote slices (<=80 runes, with date).
func UserQuotes(e *entry.Entry, limit int) []string {
	return UserQuotesWith(nil, e, limit)
}

// UserQuotesWith is like UserQuotes, resolving externalized Evidence quotes via st when provided.
func UserQuotesWith(st *store.State, e *entry.Entry, limit int) []string {
	if e == nil || limit <= 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	evList := st.EntryEvidence(e)
	for i := len(evList) - 1; i >= 0 && len(out) < limit; i-- {
		ev := evList[i]
		if ev.Who != entry.WhoSelf || entry.IsExcludedOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
			continue
		}
		q := strings.Join(strings.Fields(st.QuoteOf(ev)), " ")
		if q == "" {
			continue
		}
		k := norm.Q(q)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		if r := []rune(q); len(r) > quoteSliceMost {
			q = string(r[:quoteSliceMost]) + "…"
		}
		if ev.Day != "" {
			out = append(out, "原话：「"+q+"」（"+ev.Day+"）")
		} else {
			out = append(out, "原话：「"+q+"」")
		}
	}
	return out
}

// FormatEntity renders one EntityContext (1-hop skeleton edges, anchored rules, and L0 quote slices).
func FormatEntity(ec EntityContext) string {
	var b strings.Builder
	title := ec.Name
	if ec.Type != "" {
		title += "（" + ec.Type + "）"
	}
	fmt.Fprintf(&b, "## 实体骨架 1 跳展开：%s\n", title)
	if len(ec.Skeleton) > 0 {
		b.WriteString("骨架关系：\n")
		for _, se := range ec.Skeleton {
			if se.ValidFrom != "" {
				fmt.Fprintf(&b, "- %s -[%s]-> %s（%s）\n", se.From, se.Predicate, se.To, se.ValidFrom)
			} else {
				fmt.Fprintf(&b, "- %s -[%s]-> %s\n", se.From, se.Predicate, se.To)
			}
		}
	}
	if len(ec.Rules) > 0 {
		b.WriteString("挂靠规矩与决定：\n")
		for _, r := range ec.Rules {
			b.WriteString(Format(r))
		}
	}
	if len(ec.Quotes) > 0 {
		b.WriteString("相关原话：\n")
		for _, q := range ec.Quotes {
			fmt.Fprintf(&b, "- %s\n", q)
		}
	}
	return b.String()
}
