package daemonalert_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestLocalWiringContract pins the three edges that a unit fake cannot exercise: manager.hello advertises the
// capability, the owner-only node route accepts the method, and the relay delivery path marks cooldown without the
// report-turn push list. It also keeps the feature off the external HTTP route table.
func TestLocalWiringContract(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	dir := filepath.Dir(thisFile)
	read := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}
	if bus := read("../../bus.go"); !strings.Contains(bus, "assistantwire.CapabilityDaemonAlertWake") {
		t.Fatal("manager.hello does not advertise daemon_alert_wake")
	}
	if routes := read("../../../node/local_routes.go"); !strings.Contains(routes, `"conversation.daemon_alert"`) {
		t.Fatal("node.sock owner route does not accept conversation.daemon_alert")
	}
	if conversations := read("../../conversations.go"); !strings.Contains(conversations, "assistantwire.DaemonAlertTool}") {
		t.Fatal("daemon alerts are not in the non-report notice source list")
	} else if !strings.Contains(conversations, "s.relays.daemonAlerts.MarkDelivered") {
		t.Fatal("relay delivery does not record the daemon-alert cooldown")
	}

	wireDir := filepath.Join(dir, "..", "..", "..", "assistantwire")
	entries, err := os.ReadDir(wireDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(wireDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "RouteConversationDaemonAlert") {
			t.Fatalf("%s registers an external daemon-alert HTTP route", entry.Name())
		}
	}
}
