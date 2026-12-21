package bgjob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

const discoveryInterval = 10 * time.Minute

type dedupJobStore interface {
	SupervisedJobByDedupKey(context.Context, string) (w.Job, error)
}

type jobProviderLister interface {
	JobProviders() []string
}

// discoverLongRunning enrolls only lines that explicitly opt in through the
// existing jobs.status declaration. Discovery is additive: an existing row is
// never re-enabled or replaced, so operator silence, acknowledgement and
// threshold edits survive provider restarts.
func (m *Module) discoverLongRunning(ctx context.Context, st Store, now time.Time) {
	if now.Before(m.discoverNext) {
		return
	}

	probes := m.probes()
	if probes == nil {
		return
	}
	lister, ok := probes.(jobProviderLister)
	if !ok {
		return
	}
	byDedup, ok := st.(dedupJobStore)
	if !ok {
		return
	}
	owner, ok := m.discoveryOwner(ctx, st)
	if !ok {
		return
	}
	// Only providers with a registered probe or a jobs.changed hint are known.
	providers := lister.JobProviders()
	if len(providers) == 0 {
		return
	}
	m.discoverNext = now.Add(discoveryInterval)
	for _, provider := range providers {
		if provider == "" || ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		result, err := probes.ProbeJobs(readCtx, provider)
		cancel()
		if err != nil {
			continue
		}
		for _, snapshot := range result.Jobs {
			if !snapshot.LongRunning || !validPart(snapshot.JobKey) || ctx.Err() != nil {
				continue
			}
			m.ensureLongRunningJob(ctx, st, byDedup, provider, snapshot.JobKey, owner, now)
		}
	}
}

func (m *Module) discoveryOwner(ctx context.Context, st Store) (string, bool) {
	var profile ownerProfile
	if found, err := st.Setting(ctx, settings.ProfileKey, &profile); err != nil {
		m.host.Logf("background job discovery: read ownership settings: %v", err)
		return "", false
	} else if !found {
		profile = ownerProfile{}
	}
	main, _, _, _ := m.host.JobRoute(ctx, "")
	if profile.Main == "" {
		profile.Main = main
	}
	eligible := func(id string) bool {
		if id == "" {
			return false
		}
		if id == profile.Main {
			return true
		}
		_, _, private, _ := m.host.JobRoute(ctx, id)
		return !private
	}
	owner := resolveJobOwner("", "managed", "", profile.BackgroundSupervisor, profile.Main, eligible)
	return owner, owner != ""
}

func (m *Module) ensureLongRunningJob(ctx context.Context, st Store, byDedup dedupJobStore, provider, jobKey, owner string, now time.Time) {
	probe := w.Job{
		ProbeKind:   "extension_rpc",
		ProbeTarget: provider,
		ProbeSpec:   w.ProbeSpec{JobKey: jobKey},
	}
	probe = modeladapt.Registration(probe)
	if _, err := byDedup.SupervisedJobByDedupKey(ctx, probe.DedupKey); err == nil {
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		m.host.Logf("background job discovery: read line %s/%s: %v", provider, jobKey, err)
		return
	}
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		m.host.Logf("background job discovery: create id: %v", err)
		return
	}
	j := w.Job{
		ID: w.JobID("bgj_" + hex.EncodeToString(raw[:])), SupervisorID: w.SupervisorID(owner),
		Title: "Extension line " + jobKey, ProbeKind: probe.ProbeKind, ProbeTarget: provider,
		ProbeSpec: probe.ProbeSpec, PollIntervalSec: 60, StepTimeoutSec: 900,
		MaxRestSec: 86400, EscalateAfterSec: 1800,
		// progress_at is a heartbeat even when the line has no meaningful cursor.
		RequireCursorMove: false, Enabled: true, ObservedState: w.StateUnknown,
		AlertState: "healthy", NextPollAt: now, CreatedAt: now, UpdatedAt: now,
		ManagementMode: "managed", DedupKey: probe.DedupKey,
	}
	j = modeladapt.Registration(j)
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		m.host.Logf("background job discovery: enroll %s/%s: %v", provider, jobKey, err)
	}
}
