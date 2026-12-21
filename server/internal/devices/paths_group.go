package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func (d *Devices) loadPathUIDs(ctx context.Context) {
	d.fleet.mu.Lock()
	d.fleet.init()
	d.fleet.mu.Unlock()
	if d.opts.Store == nil {
		return
	}
	var uids, ids map[string]string
	_, uidsErr := d.opts.Store.Setting(ctx, "mesh.path_uids", &uids)
	if uidsErr != nil {
		d.logf("mesh: load path uids: %v", uidsErr)
	}
	_, idsErr := d.opts.Store.Setting(ctx, "mesh.machine_ids", &ids)
	if idsErr != nil {
		d.logf("mesh: load machine ids: %v", idsErr)
	}
	d.fleet.mu.Lock()
	d.fleet.uidsLoadFailed = uidsErr != nil
	d.fleet.idsLoadFailed = idsErr != nil
	for k, v := range uids {
		if _, exists := d.fleet.uids[k]; !exists {
			d.fleet.uids[k] = v
		}
	}
	for k, v := range ids {
		if _, exists := d.fleet.ids[k]; !exists {
			d.fleet.ids[k] = v
		}
	}
	if len(uids) > 0 {
		d.fleet.uidGen++
		d.fleet.savedUIDGen = max(d.fleet.savedUIDGen, d.fleet.uidGen)
	}
	if len(ids) > 0 {
		d.fleet.idGen++
		d.fleet.savedIDGen = max(d.fleet.savedIDGen, d.fleet.idGen)
	}
	d.fleet.mu.Unlock()
}
func (d *Devices) learnUID(p *nodePath, uid string) {
	if uid == "" || p == nil {
		return
	}
	d.fleet.mu.Lock()
	d.fleet.init()
	same := d.fleet.uids[p.key] == uid
	if !same {
		d.fleet.uids[p.key], d.fleet.uidGen = uid, d.fleet.uidGen+1
	}
	d.fleet.mu.Unlock()
	if !same {
		if d.opts.Store != nil {
			go d.saveFleetMap(true)
		}
		d.fleetRegroup()
		d.spreadAttention()
		d.netRecheckConfig()
	}
}
func (d *Devices) saveFleetMap(uids bool) {
	f := &d.fleet
	saveMu, src, genP, savedP, key := &f.saveIDs, &f.ids, &f.idGen, &f.savedIDGen, "mesh.machine_ids"
	if uids {
		saveMu, src, genP, savedP, key = &f.saveUIDs, &f.uids, &f.uidGen, &f.savedUIDGen, "mesh.path_uids"
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	f.mu.Lock()
	loadFailed := f.idsLoadFailed
	if uids {
		loadFailed = f.uidsLoadFailed
	}
	data, gen, saved := maps.Clone(*src), *genP, *savedP
	f.mu.Unlock()
	if loadFailed {
		return
	}
	if gen >= saved {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := d.opts.Store.PutSetting(ctx, key, data); err != nil {
			if uids {
				d.logf("mesh: save path uids: %v", err)
			} else {
				d.logf("mesh: save machine ids: %v", err)
			}
			return
		}
		f.mu.Lock()
		*savedP = max(*savedP, gen)
		f.mu.Unlock()
	}
}

// waits: the hub.json entry id waits for its owner to confirm it (the hub's handover; hub machine_trust.go). The uid
// its node reports is the node's own word, so until then it is remembered and stands for nothing. The entry is not
// grouped on it (fleetRegroup): its connection would carry a confirmed computer's calls. Nor is it on the entry's
// card (decorate): the hub lists one card a uid, and the apps confirm or reject the entry on its own. It counts once
// the handover no longer lists the entry. While the hub cannot say which wait (PendingUnknown) uids count as before:
// it and the assistant keep every computer out until it can.
func waits(cfg devicewire.Config, id string) bool { return slices.Contains(cfg.Pending, id) }

func (d *Devices) fleetRegroup() {
	f := &d.fleet
	f.mu.Lock()
	f.init()
	cfgs, cfgSnapshot := d.cfgMachines(), d.config()
	var all []*nodePath
	for _, m := range cfgs {
		all = append(all, cfgPath(m))
	}
	if cfgSnapshot.Mesh != nil && !cfgSnapshot.Mesh.Member {
		members := slices.Clone(cfgSnapshot.Mesh.Members)
		slices.SortFunc(members, func(a, b devicewire.MemberRecord) int { return cmp.Compare(a.HubID, b.HubID) })
		for _, r := range members {
			for _, rm := range r.Machines {
				all = append(all, &nodePath{key: "hub:" + r.HubID + "/" + rm.ID, via: viaHub, hub: r.HubID, mid: rm.ID, rec: rm})
			}
		}
	}
	type group struct {
		key   string
		paths []*nodePath
	}
	var groups, pending []*group
	byKey := make(map[string]*group, len(all))
	for _, p := range all {
		k := "p:" + p.key
		if uid := f.uids[p.key]; uid != "" && (p.src == nil || !waits(cfgSnapshot, p.src.cfg.ID)) {
			k = "u:" + uid
		}
		if byKey[k] == nil {
			byKey[k] = &group{key: k}
			groups = append(groups, byKey[k])
		}
		byKey[k].paths = append(byKey[k].paths, p)
	}
	newPaths, newPathOwner, newAbsorbed := make(map[*Machine][]*nodePath, len(groups)), make(map[string]*Machine, len(all)), map[*Machine]*Machine{}
	newDerived, newDerivedByID := map[string]*Machine{}, map[string]*Machine{}
	taken := make(map[string]bool, len(cfgs)+len(f.derived))
	for _, m := range cfgs {
		taken[m.cfg.ID] = true
	}
	setOwner := func(m *Machine, ps []*nodePath) {
		newPaths[m] = ps
		for _, p := range ps {
			newPathOwner[p.key] = m
		}
	}
	var listed, derivedList []*Machine
	for _, g := range groups {
		var owner *Machine
		for _, p := range g.paths {
			if p.src != nil && owner == nil {
				owner = p.src
			} else if p.src != nil {
				newAbsorbed[p.src] = owner
			}
		}
		if owner == nil {
			pending = append(pending, g)
		} else {
			setOwner(owner, orderPaths(g.paths))
			listed = append(listed, owner)
		}
	}
	prevOf, prevIDs, used := map[string]*Machine{}, make(map[string]bool, len(f.derived)), map[*Machine]bool{}
	for _, m := range f.derived {
		taken[m.cfg.ID], prevIDs[m.cfg.ID] = true, true
		for _, p := range f.paths[m] {
			prevOf[p.key] = m
		}
	}
	renamed := false
	for _, g := range pending {
		var m *Machine
		for _, p := range g.paths {
			if prev := prevOf[p.key]; prev != nil && !used[prev] {
				m = prev
				break
			}
		}
		ps := orderPaths(g.paths)
		if m == nil {
			var cfg MachineConfig
			_ = json.Unmarshal(ps[0].rec.Cfg, &cfg)
			id := f.ids[g.key]
			if id == "" || taken[id] && !prevIDs[id] {
				id = derivedID(ps[0], taken, hubNameCfg(cfgSnapshot, ps[0].hub))
			}
			taken[id], cfg.ID, cfg.Kind, cfg.Name = true, id, kindHub, cmp.Or(cfg.Name, ps[0].mid)
			m = newMachine(d, cfg)
			if prev := f.derivedByID[id]; prev != nil {
				m.advanceConnEpoch(prev.connEpoch.Load())
			}
			m.raw, m.derived = ps[0].rec.Cfg, true
		} else {
			var cfg struct{ Name string }
			_ = json.Unmarshal(ps[0].rec.Cfg, &cfg)
			renamed = m.setName(cmp.Or(cfg.Name, ps[0].mid)) || renamed
		}
		setOwner(m, ps)
		used[m], f.ids[g.key], newDerived[g.key], newDerivedByID[m.cfg.ID] = true, m.cfg.ID, m, m
		derivedList = append(derivedList, m)
	}
	slices.SortFunc(derivedList, func(a, b *Machine) int { return cmp.Compare(a.cfg.ID, b.cfg.ID) })
	var gone []*Machine
	cancels := map[*Machine]context.CancelFunc{}
	for _, m := range f.derived {
		if !used[m] {
			gone, cancels[m] = append(gone, m), f.cancel[m]
			delete(f.cancel, m)
		}
	}
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	type derivedStart struct {
		m     *Machine
		mctx  context.Context
		hubID string
	}
	var started []derivedStart
	for _, m := range newDerived {
		if f.cancel[m] == nil {
			var hubID string
			if ps := newPaths[m]; len(ps) > 0 {
				hubID = ps[0].hub
			}
			var mctx context.Context
			if ctx != nil {
				var cancel context.CancelFunc
				mctx, cancel = context.WithCancel(ctx)
				f.cancel[m], m.ctx = cancel, mctx
			}
			started = append(started, derivedStart{m: m, mctx: mctx, hubID: hubID})
		}
	}
	changed := len(gone) > 0 || len(started) > 0 || !maps.Equal(newAbsorbed, f.absorbed) || !samePaths(f.paths, newPaths)
	f.derived, f.derivedByID, f.absorbed, f.paths, f.pathOwner = newDerived, newDerivedByID, newAbsorbed, newPaths, newPathOwner
	f.order = append(listed, derivedList...)
	nIDs := len(f.ids)
	maps.DeleteFunc(f.ids, func(k, _ string) bool { return newDerived[k] == nil })
	if len(f.ids) != nIDs || changed {
		f.idGen++
	}
	var wake []*Machine
	if changed {
		close(f.changed)
		f.changed = make(chan struct{})
		wake = slices.AppendSeq(slices.Clone(cfgs), maps.Keys(newPaths))
	}
	f.mu.Unlock()
	d.netCutBeforeStop(gone, nil)
	for m, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
		d.metrics.raiseEpochFloor(m.cfg.ID, m.connEpoch.Load())
		d.logf("[%s] no longer reachable through any hub of the group: removed", m.cfg.ID)
		if cur := d.machineByID(m.cfg.ID); cur == nil {
			d.forgetMachine(m.cfg.ID)
		} else if cur != m {
			cur.advanceConnEpoch(max(m.connEpoch.Load(), d.metrics.activeEpochOf(m.cfg.ID), d.metrics.activeEpochOf(cur.cfg.ID)))
		}
	}
	for _, sd := range started {
		d.logf("[%s] a member's computer: reached through %s", sd.m.cfg.ID, hubNameCfg(cfgSnapshot, sd.hubID))
		if sd.mctx != nil {
			sd.m.advanceConnEpoch(d.metrics.activeEpochOf(sd.m.cfg.ID))
			d.workers.Add(1)
			go func(m *Machine, mctx context.Context) { defer d.workers.Done(); m.run(mctx) }(sd.m, sd.mctx)
		}
	}
	for _, m := range wake {
		m.wake()
	}
	if changed && d.opts.Store != nil {
		go d.saveFleetMap(false)
	}
	if changed || renamed {
		d.changed()
	}
}
func derivedID(p *nodePath, taken map[string]bool, hubName string) string {
	if !taken[p.mid] {
		return p.mid
	}
	suf := hubSlug(hubName, p.hub)
	id := p.mid + "@" + suf
	if taken[id] {
		id += "-" + shortID(p.hub)
	}
	for n := 2; taken[id]; n++ {
		id = p.mid + "@" + suf + "-" + shortID(p.hub) + "-" + strconv.Itoa(n)
	}
	return id
}
func orderPaths(ps []*nodePath) []*nodePath {
	slices.SortStableFunc(ps, func(a, b *nodePath) int {
		if a.src != nil && b.src != nil {
			return 0
		}
		if a.src != nil {
			return -1
		}
		if b.src != nil {
			return 1
		}
		return cmp.Or(cmp.Compare(a.hub, b.hub), cmp.Compare(a.mid, b.mid))
	})
	return ps
}
func samePaths(a, b map[*Machine][]*nodePath) bool {
	return maps.EqualFunc(a, b, func(pa, pb []*nodePath) bool {
		return slices.EqualFunc(pa, pb, func(x, y *nodePath) bool { return x.key == y.key && x.src == y.src && x.rec.Avail == y.rec.Avail })
	})
}
func (d *Devices) wakeOwnerOf(m *Machine) {
	d.fleet.mu.Lock()
	to := d.fleet.absorbed[m]
	d.fleet.mu.Unlock()
	if to != nil {
		to.wake()
	}
}
func (d *Devices) parkReason(m *Machine) string {
	if d.isMachineRevoked(m) {
		return "revoked"
	}
	if mesh := d.config().Mesh; mesh != nil && mesh.Member {
		return "由中心 Persona 服务器「" + mesh.CenterName + "」连着"
	}
	d.fleet.mu.Lock()
	defer d.fleet.mu.Unlock()
	if to := d.fleet.absorbed[m]; to != nil {
		return "和「" + to.name() + "」是同一台电脑"
	}
	if _, ok := d.fleet.paths[m]; m.derived && !ok {
		return "removed"
	}
	return ""
}
func hubSlug(name, hubID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if s := b.String(); len(s) > 0 && s[len(s)-1] != '-' {
			b.WriteByte('-')
		}
	}
	return cmp.Or(strings.Trim(b.String(), "-"), shortID(hubID))
}
func shortID(hubID string) string { return hubID[:min(len(hubID), 6)] }
