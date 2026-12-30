package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func installSecretCheckExt(t *testing.T, r *Registry, pkgBase, id, version string, schemes, secretNames []string, settingsCheck bool) {
	t.Helper()
	dir := filepath.Join(pkgBase, id+"-"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	contributes := map[string]any{
		"providers": []any{map[string]any{"id": id + "-p", "name": id, "base_url": "https://provider.example.com"}},
	}
	m := map[string]any{
		"manifest_version": 1,
		"id":               id,
		"name":             id,
		"version":          version,
		"contributes":      contributes,
	}
	if settingsCheck {
		m["settings_check"] = true
	}
	if len(schemes) > 0 {
		m["engines"] = map[string]any{"extension_protocol": 1}
		m["runtime"] = map[string]any{"command": "run.sh"}
		m["activation_events"] = []string{"on_startup"}
		contributes["secret_providers"] = []any{
			map[string]any{"id": id + "-vault", "name": id + " Vault", "schemes": schemes},
		}
		if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if len(secretNames) > 0 {
		var specs []any
		for _, name := range secretNames {
			specs = append(specs, map[string]any{"name": name, "title": name})
		}
		m["secrets"] = specs
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pv, err := r.Preview(t.Context(), "dir:"+dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestSetSecretReferenceFailsClosedWhenProviderDisabledMidFlight(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	installSecretCheckExt(t, r, pkgBase, "z-vault", "1.0.0", []string{"vlt"}, nil, false)
	installSecretCheckExt(t, r, pkgBase, "alpha-app", "1.0.0", nil, []string{"token"}, true)

	checkEntered := make(chan struct{})
	checkRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseCheck := func() { releaseOnce.Do(func() { close(checkRelease) }) }
	t.Cleanup(releaseCheck)

	r.SettingsCheck = func(ctx context.Context, p *Extension, _ json.RawMessage, _ map[string]string) error {
		if p.Record.ID == "alpha-app" {
			close(checkEntered)
			select {
			case <-checkRelease:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "cli")
	}()

	select {
	case <-checkEntered:
	case err := <-errCh:
		t.Fatalf("SetSecretReference finished before SettingsCheck barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SettingsCheck")
	}

	if err := r.SetEnabled(ctx, "z-vault", false, "cli"); err != nil {
		releaseCheck()
		t.Fatalf("SetEnabled(false) failed: %v", err)
	}
	releaseCheck()

	var err error
	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SetSecretReference")
	}
	if messageKey(err) != "extension-status.secret_no_provider" {
		t.Fatalf("SetSecretReference error = %v (key=%q), want extension-status.secret_no_provider", err, messageKey(err))
	}
	store.mu.Lock()
	stored := store.secrets["alpha-app"]["token"]
	store.mu.Unlock()
	if stored != "" {
		t.Fatalf("secret reference persisted despite disabled provider: %q", stored)
	}
	if refs := r.ReferencesTo(ctx, []string{"vlt"}); len(refs) != 0 {
		t.Fatalf("unexpected references recorded: %+v", refs)
	}
}

func TestSetSecretReferenceFailsClosedWhenProviderUninstalledMidFlight(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	installSecretCheckExt(t, r, pkgBase, "z-vault", "1.0.0", []string{"vlt"}, nil, false)
	installSecretCheckExt(t, r, pkgBase, "alpha-app", "1.0.0", nil, []string{"token"}, true)

	checkEntered := make(chan struct{})
	checkRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseCheck := func() { releaseOnce.Do(func() { close(checkRelease) }) }
	t.Cleanup(releaseCheck)

	r.SettingsCheck = func(ctx context.Context, p *Extension, _ json.RawMessage, _ map[string]string) error {
		if p.Record.ID == "alpha-app" {
			close(checkEntered)
			select {
			case <-checkRelease:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "cli")
	}()

	select {
	case <-checkEntered:
	case err := <-errCh:
		t.Fatalf("SetSecretReference finished before SettingsCheck barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SettingsCheck")
	}

	if err := r.Uninstall(ctx, "z-vault", false, "cli"); err != nil {
		releaseCheck()
		t.Fatalf("Uninstall(z-vault) failed: %v", err)
	}
	releaseCheck()

	var err error
	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SetSecretReference")
	}
	if messageKey(err) != "extension-status.secret_no_provider" {
		t.Fatalf("SetSecretReference error = %v (key=%q), want extension-status.secret_no_provider", err, messageKey(err))
	}
	store.mu.Lock()
	stored := store.secrets["alpha-app"]["token"]
	store.mu.Unlock()
	if stored != "" {
		t.Fatalf("secret reference persisted despite uninstalled provider: %q", stored)
	}
}

func TestSetSecretReferenceFailsClosedWhenUpgradedToOwnSchemeMidFlight(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	installSecretCheckExt(t, r, pkgBase, "z-vault", "1.0.0", []string{"vlt"}, nil, false)
	installSecretCheckExt(t, r, pkgBase, "alpha-app", "1.0.0", nil, []string{"token"}, true)

	// Prepare v2.0.0 of alpha-app that claims scheme "vlt" itself.
	v2Dir := filepath.Join(pkgBase, "alpha-app-2.0.0")
	if err := os.MkdirAll(v2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"manifest_version":  1,
		"id":                "alpha-app",
		"name":              "alpha-app",
		"version":           "2.0.0",
		"settings_check":    true,
		"engines":           map[string]any{"extension_protocol": 1},
		"runtime":           map[string]any{"command": "run.sh"},
		"activation_events": []string{"on_startup"},
		"secrets":           []any{map[string]any{"name": "token", "title": "token"}},
		"contributes": map[string]any{
			"providers":        []any{map[string]any{"id": "alpha-app-p", "name": "alpha-app", "base_url": "https://provider.example.com"}},
			"secret_providers": []any{map[string]any{"id": "alpha-vault", "name": "Alpha Vault", "schemes": []string{"vlt"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	checkEntered := make(chan struct{})
	checkRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseCheck := func() { releaseOnce.Do(func() { close(checkRelease) }) }
	t.Cleanup(releaseCheck)

	r.SettingsCheck = func(ctx context.Context, p *Extension, _ json.RawMessage, _ map[string]string) error {
		if p.Record.ID == "alpha-app" {
			close(checkEntered)
			select {
			case <-checkRelease:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "cli")
	}()

	select {
	case <-checkEntered:
	case err := <-errCh:
		t.Fatalf("SetSecretReference finished before SettingsCheck barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SettingsCheck")
	}

	// Uninstall z-vault mid-flight so alpha-app v2.0.0 can claim "vlt" and upgrade.
	if err := r.Uninstall(ctx, "z-vault", false, "cli"); err != nil {
		releaseCheck()
		t.Fatalf("Uninstall(z-vault) failed: %v", err)
	}
	pv2, err := r.Preview(ctx, "dir:"+v2Dir, "alpha-app")
	if err != nil {
		releaseCheck()
		t.Fatalf("Preview(alpha-app v2) failed: %v", err)
	}
	if _, err := r.Upgrade(ctx, "alpha-app", pv2.ID, pv2.Digest, "cli"); err != nil {
		releaseCheck()
		t.Fatalf("Upgrade(alpha-app) failed: %v", err)
	}
	releaseCheck()

	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SetSecretReference")
	}
	if err == nil {
		t.Fatal("SetSecretReference succeeded after alpha-app upgraded to own scheme")
	}
	store.mu.Lock()
	stored := store.secrets["alpha-app"]["token"]
	store.mu.Unlock()
	if stored != "" {
		t.Fatalf("self-referential secret persisted: %q", stored)
	}
}

func TestSetSecretReferenceConcurrentDisableRace(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	installSecretCheckExt(t, r, pkgBase, "z-vault", "1.0.0", []string{"vlt"}, nil, false)
	installSecretCheckExt(t, r, pkgBase, "alpha-app", "1.0.0", nil, []string{"token"}, true)

	r.SettingsCheck = func(context.Context, *Extension, json.RawMessage, map[string]string) error {
		return nil
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "cli")
			}
		}()
		go func(iter int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = r.SetEnabled(ctx, "z-vault", (iter+j)%2 == 0, "cli")
			}
		}(i)
	}
	wg.Wait()

	// Leave provider disabled and confirm a subsequent SetSecretReference always fails closed.
	if err := r.SetEnabled(ctx, "z-vault", false, "cli"); err != nil {
		t.Fatal(err)
	}
	_ = r.DeleteSecret(ctx, "alpha-app", "token", "cli")
	err := r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "cli")
	if messageKey(err) != "extension-status.secret_no_provider" {
		t.Fatalf("SetSecretReference with disabled provider = %v, want secret_no_provider", err)
	}
	store.mu.Lock()
	stored := store.secrets["alpha-app"]["token"]
	store.mu.Unlock()
	if stored != "" {
		t.Fatalf("secret unexpectedly present: %q", stored)
	}
}
