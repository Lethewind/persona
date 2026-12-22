package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// carPreflightServeParityReport records 1:1 isomorphism checks between car-preflight's single-source day bundle
// and an actual offline `enkeep-memory serve -as-of <prevDay(day)>` subprocess over stdin/stdout JSON-RPC.
type carPreflightServeParityReport struct {
	DaysTotal           int      `json:"days_total"`
	Days4KStandingExact int      `json:"days_4k_standing_exact"`
	DaysArm0PoolExact   int      `json:"days_arm0_pool_exact"`
	CasesTotal          int      `json:"cases_total"`
	Arm0CasesExact      int      `json:"arm0_cases_exact"`
	Arm0EntityExact     int      `json:"arm0_entity_exact"`
	Arm0CallsTotal      int      `json:"arm0_calls_total"`
	Arm0Jaccard         float64  `json:"arm0_jaccard"`
	MismatchDays        []string `json:"mismatch_days,omitempty"`
	Arm0MismatchCaseIDs []string `json:"arm0_mismatch_case_ids,omitempty"`
	FullIsomorphismPass bool     `json:"full_isomorphism_pass"`
}

// fetchServeMemoryEntries spawns `<serveBin> serve -as-of <asOfDay>` on dayDir, performs a real JSON-RPC
// `initialize` + paginated `memory.entries` read to completion, and returns the complete []memsrc.Entry wire pool.
func fetchServeMemoryEntries(serveBin, dayDir, asOfDay, promoteMode string, residentBytes int) ([]memsrc.Entry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, serveBin, "serve", "-as-of", asOfDay)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("serve stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("serve stdout pipe: %w", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start serve: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewScanner(stdout)
	reader.Buffer(make([]byte, 64*1024), 64*1024*1024)

	seq := 0
	callRPC := func(method string, params any) (json.RawMessage, error) {
		seq++
		id := fmt.Sprintf("p-%d", seq)
		rawParams, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		req := struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}{ID: id, Method: method, Params: rawParams}
		b, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			return nil, fmt.Errorf("write %s: %w (stderr: %s)", method, err, strings.TrimSpace(stderrBuf.String()))
		}
		for reader.Scan() {
			var resp struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Event  string          `json:"event"`
				Result json.RawMessage `json:"result"`
				Error  *ext.Error      `json:"error"`
			}
			if json.Unmarshal(reader.Bytes(), &resp) != nil {
				continue
			}
			if resp.ID != id {
				continue
			}
			if resp.Error != nil {
				return nil, fmt.Errorf("rpc %s error (%s): %s", method, resp.Error.Code, resp.Error.Message)
			}
			return resp.Result, nil
		}
		if err := reader.Err(); err != nil {
			return nil, fmt.Errorf("read %s: %w", method, err)
		}
		return nil, fmt.Errorf("eof waiting for %s (stderr: %s)", method, strings.TrimSpace(stderrBuf.String()))
	}

	cfgMap := map[string]any{
		"pause_background":             true,
		"standing_auto_promote":        promoteMode,
		"resident_bytes":               residentBytes,
		"people_portrait_dual_channel": true,
	}
	cfgRaw, _ := json.Marshal(cfgMap)
	initParams := wire.InitializeParams{
		Protocol:  ext.Protocol,
		Hub:       wire.HubInfo{Role: "member", Locale: "zh-Hans"},
		Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dayDir},
		Config:    cfgRaw,
	}
	if _, err := callRPC(wire.MethodInitialize, initParams); err != nil {
		return nil, err
	}

	var all []memsrc.Entry
	after := ""
	for page := 0; page < 200; page++ {
		resRaw, err := callRPC("memory.entries", map[string]any{
			"contribution": memorySourceID,
			"limit":        memsrc.MaxLimit,
			"after":        after,
		})
		if err != nil {
			return nil, err
		}
		var pageRes memsrc.Result
		if err := json.Unmarshal(resRaw, &pageRes); err != nil {
			return nil, fmt.Errorf("decode memory.entries page %d: %w", page, err)
		}
		all = append(all, pageRes.Entries...)
		if !pageRes.HasMore || pageRes.After == "" {
			break
		}
		after = pageRes.After
	}
	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	return all, nil
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func wireJSONEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	ba, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ba) == string(bb)
}

func memsrcEntryEqual(a, b memsrc.Entry) bool {
	return a.ID == b.ID &&
		a.Text == b.Text &&
		a.Facet == b.Facet &&
		a.Status == b.Status &&
		a.OriginSpace == b.OriginSpace &&
		a.Standing == b.Standing &&
		a.Rank == b.Rank &&
		a.Layer == b.Layer &&
		a.Domain == b.Domain &&
		a.Topic == b.Topic &&
		a.SourceRef == b.SourceRef &&
		a.UpdatedAt == b.UpdatedAt &&
		boolPtrEqual(a.SpeakerVerified, b.SpeakerVerified) &&
		a.Supersedes == b.Supersedes &&
		slices.Equal(a.Categories, b.Categories) &&
		slices.Equal(a.Subjects, b.Subjects) &&
		wireJSONEqual(a.Where, b.Where) &&
		wireJSONEqual(a.Who, b.Who) &&
		wireJSONEqual(a.When, b.When)
}

func memsrcPoolEqual(a, b []memsrc.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !memsrcEntryEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// filterHubActivePool projects raw memory.entries wire responses through Hub's memoryExtensionBatchOf
// admission & ordering rules (Status == "active", non-empty Text, ID dedup, Standing desc, Rank desc),
// matching collabHubPoolFromBundle 1:1.
func filterHubActivePool(raw []memsrc.Entry) []memsrc.Entry {
	var all []memsrc.Entry
	seen := map[string]bool{}
	for _, e := range raw {
		if seen[e.ID] || e.Status != "active" || strings.TrimSpace(e.Text) == "" {
			continue
		}
		seen[e.ID] = true
		all = append(all, e)
	}
	slices.SortStableFunc(all, func(x, y memsrc.Entry) int {
		if x.Standing != y.Standing {
			if x.Standing {
				return -1
			}
			return 1
		}
		if x.Rank != y.Rank {
			if x.Rank > y.Rank {
				return -1
			}
			return 1
		}
		return 0
	})
	return all
}

func memsrcStandingLines(pool []memsrc.Entry) []string {
	var out []string
	for _, e := range pool {
		if !e.Standing {
			break
		}
		if !hubVisible(e) || strings.HasPrefix(e.ID, "person:") || strings.HasPrefix(e.ID, "portrait:cat:") {
			continue
		}
		out = append(out, "- "+e.Text)
	}
	return out
}

func entryIDList(entries []memsrc.Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func idListJaccard(a, b []string) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1.0
	}
	sa := make(map[string]bool, len(a))
	for _, id := range a {
		sa[id] = true
	}
	sb := make(map[string]bool, len(b))
	for _, id := range b {
		sb[id] = true
	}
	inter := 0
	for id := range sa {
		if sb[id] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 1.0
	}
	return float64(inter) / float64(union)
}

// verifyDayServeParity runs offline `enkeep-memory serve -as-of <bundle.asOfDay>` on a temporary day-slice
// directory and compares 4K standing, 16K Arm-0 pool, entity sections, and recall outputs against car-preflight.
func verifyDayServeParity(
	serveBin, srcStatePath, day, promoteMode string,
	bundle heV05DayBundle,
	hub4A0 string,
	poolA0 []memsrc.Entry,
	standIDsA0, standTextsA0 map[string]bool,
	dayIncs []collabIncident,
	tagsByID map[string][]string,
	acc *carPreflightServeParityReport,
	arm0JaccardSum *float64,
) error {
	tmpDir, err := os.MkdirTemp("", "enkeep-serve-parity-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	if err := writeCarPreflightDaySliceDir(tmpDir, srcStatePath, day, bundle); err != nil {
		return err
	}

	srvRaw4K, err := fetchServeMemoryEntries(serveBin, tmpDir, bundle.asOfDay, promoteMode, evalBudget4K)
	if err != nil {
		return fmt.Errorf("serve 4K day=%s: %w", day, err)
	}
	srvRawA0, err := fetchServeMemoryEntries(serveBin, tmpDir, bundle.asOfDay, promoteMode, evalBudgetMax)
	if err != nil {
		return fmt.Errorf("serve 16K arm0 day=%s: %w", day, err)
	}
	srvPoolA0 := filterHubActivePool(srvRawA0)

	acc.DaysTotal++
	dayOK := true
	if strings.Join(memsrcStandingLines(srvRaw4K), "\n") == hub4A0 {
		acc.Days4KStandingExact++
	} else {
		dayOK = false
	}
	if memsrcPoolEqual(srvPoolA0, poolA0) {
		acc.DaysArm0PoolExact++
	} else {
		dayOK = false
	}
	if !dayOK {
		acc.MismatchDays = append(acc.MismatchDays, day)
	}

	srvStandIDsA0, srvStandTextsA0 := standingIDsAndTextsFromPool(srvPoolA0, nil, memsrcStandingLines(srvRawA0))

	for _, inc := range dayIncs {
		acc.CasesTotal++
		tags := tagsByID[inc.ID]

		_, preHitsA0 := hubRecallAll(poolA0, tags, decisionsQueryMaxBytes)
		_, srvHitsA0 := hubRecallAll(srvPoolA0, tags, decisionsQueryMaxBytes)
		preEntA0, _, _ := hubMainEntityMemorySection(poolA0, hubVisible, standIDsA0, standTextsA0, inc.Situation, hubMainEntityMaxBytes)
		srvEntA0, _, _ := hubMainEntityMemorySection(srvPoolA0, hubVisible, srvStandIDsA0, srvStandTextsA0, inc.Situation, hubMainEntityMaxBytes)
		preIDsA0 := entryIDList(preHitsA0)
		srvIDsA0 := entryIDList(srvHitsA0)
		if preEntA0 == srvEntA0 {
			acc.Arm0EntityExact++
		}
		if slices.Equal(preIDsA0, srvIDsA0) && preEntA0 == srvEntA0 {
			acc.Arm0CasesExact++
		} else {
			acc.Arm0MismatchCaseIDs = append(acc.Arm0MismatchCaseIDs, inc.ID)
		}
		for _, tag := range tags {
			_, ph := hubRecallAll(poolA0, []string{tag}, decisionsQueryMaxBytes)
			_, sh := hubRecallAll(srvPoolA0, []string{tag}, decisionsQueryMaxBytes)
			acc.Arm0CallsTotal++
			*arm0JaccardSum += idListJaccard(entryIDList(ph), entryIDList(sh))
		}
	}
	return nil
}
