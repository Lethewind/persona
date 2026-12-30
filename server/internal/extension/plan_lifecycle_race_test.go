package extension

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlanToolsHoldOperationLockAcrossUpgradeAndUninstall(t *testing.T) {
	noMachineTools(t)
	noToolSandbox(t)
	_, nodeSpec, _ := toolFixtures(t)
	nodeArchive, _, _ := toolFixtures(t)

	fetchEntered := make(chan struct{})
	fetchRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(fetchRelease) }) }
	t.Cleanup(releaseFetch)

	var enteredOnce sync.Once
	oldFetch := Fetch
	t.Cleanup(func() { Fetch = oldFetch })
	Fetch = func(ctx context.Context, u string, w io.Writer) error {
		if u != nodeURL {
			return errors.New("unexpected URL: " + u)
		}
		enteredOnce.Do(func() { close(fetchEntered) })
		select {
		case <-fetchRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err := w.Write(nodeArchive.files[nodeURL])
		return err
	}

	r, _, _ := newTestRegistry(t)
	ctx := t.Context()

	pkgV1 := t.TempDir()
	writePackage(t, pkgV1, nil)
	pv1, err := r.Preview(ctx, "dir:"+pkgV1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.InstallPlan(ctx, pv1.ID, pv1.Digest, nil, "cli"); err != nil {
		t.Fatal(err)
	}

	pkgV2 := t.TempDir()
	writePackage(t, pkgV2, func(m map[string]any) {
		m["version"] = "2.0.0"
		m["tools"] = []any{nodeSpec}
	})
	pv2, err := r.Preview(ctx, "dir:"+pkgV2, "example-notes")
	if err != nil {
		t.Fatal(err)
	}

	upgradeDone := make(chan error, 1)
	go func() {
		_, err := r.UpgradePlan(ctx, "example-notes", pv2.ID, pv2.Digest, nil, "cli")
		upgradeDone <- err
	}()

	select {
	case <-fetchEntered:
	case err := <-upgradeDone:
		t.Fatalf("UpgradePlan finished before reaching tool download: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for UpgradePlan to enter planTools")
	}

	uninstallDone := make(chan error, 1)
	go func() {
		uninstallDone <- r.Uninstall(ctx, "example-notes", false, "cli")
	}()

	// With operationMu held across planTools, Uninstall must wait until UpgradePlan releases the fence.
	select {
	case err := <-uninstallDone:
		releaseFetch()
		<-upgradeDone
		t.Fatalf("Uninstall bypassed operation lock while planTools was active (err=%v)", err)
	case <-time.After(80 * time.Millisecond):
	}

	releaseFetch()

	select {
	case err := <-upgradeDone:
		if err != nil {
			t.Fatalf("UpgradePlan failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for UpgradePlan to finish")
	}

	select {
	case err := <-uninstallDone:
		if err != nil {
			t.Fatalf("Uninstall failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Uninstall to finish")
	}

	if got := r.Snapshot("example-notes"); got != nil {
		t.Fatalf("extension still present after Uninstall: %+v", got.Record)
	}
	if _, err := os.Stat(r.ToolsDir("example-notes")); !os.IsNotExist(err) {
		t.Fatalf("orphaned tools directory after Uninstall: %v", err)
	}
	if _, err := os.Stat(r.MachineToolsDir("example-notes")); !os.IsNotExist(err) {
		t.Fatalf("orphaned machine-tools directory after Uninstall: %v", err)
	}
}

func TestConcurrentInstallPlansWithToolsSerializeCleanly(t *testing.T) {
	noMachineTools(t)
	noToolSandbox(t)
	nodeArchive, nodeSpec, _ := toolFixtures(t)

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var fetchCalls atomic.Int32
	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)

	oldFetch := Fetch
	t.Cleanup(func() { Fetch = oldFetch })
	Fetch = func(ctx context.Context, u string, w io.Writer) error {
		if u != nodeURL {
			return errors.New("unexpected URL: " + u)
		}
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		callNum := fetchCalls.Add(1)
		if callNum == 1 {
			close(firstEntered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		} else if callNum == 2 {
			close(secondEntered)
		}
		_, err := w.Write(nodeArchive.files[nodeURL])
		return err
	}

	r, _, _ := newTestRegistry(t)
	ctx := t.Context()

	pkg1 := t.TempDir()
	writePackage(t, pkg1, func(m map[string]any) {
		m["tools"] = []any{nodeSpec}
	})
	pv1, err := r.Preview(ctx, "dir:"+pkg1, "")
	if err != nil {
		t.Fatal(err)
	}

	pkg2 := t.TempDir()
	writePackage(t, pkg2, func(m map[string]any) {
		m["tools"] = []any{nodeSpec}
	})
	pv2, err := r.Preview(ctx, "dir:"+pkg2, "")
	if err != nil {
		t.Fatal(err)
	}

	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() {
		_, err := r.InstallPlan(ctx, pv1.ID, pv1.Digest, nil, "cli")
		errCh1 <- err
	}()

	select {
	case <-firstEntered:
	case err := <-errCh1:
		t.Fatalf("first InstallPlan finished before tool fetch: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first InstallPlan tool fetch")
	}

	go func() {
		_, err := r.InstallPlan(ctx, pv2.ID, pv2.Digest, nil, "cli")
		errCh2 <- err
	}()

	select {
	case <-secondEntered:
		releaseAll()
		<-errCh1
		<-errCh2
		t.Fatal("second InstallPlan entered planTools concurrently while first InstallPlan was active")
	case <-time.After(80 * time.Millisecond):
		releaseAll()
	}

	var err1, err2 error
	select {
	case err1 = <-errCh1:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first InstallPlan")
	}
	select {
	case err2 = <-errCh2:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second InstallPlan")
	}

	if (err1 == nil) == (err2 == nil) {
		t.Fatalf("expected exactly one InstallPlan to succeed, got err1=%v err2=%v", err1, err2)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("concurrent tool downloads observed: maxInFlight=%d, want 1", maxInFlight.Load())
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("expected second InstallPlan to be rejected before fetching tools, got fetchCalls=%d", fetchCalls.Load())
	}
	if snap := r.Snapshot("example-notes"); snap == nil {
		t.Fatal("winning extension missing from registry")
	}
	if tools := r.Tools("example-notes", "1.2.0"); len(tools) != 1 || tools[0].Name != "fakenode" {
		t.Fatalf("installed tools corrupted: %+v", tools)
	}
}
