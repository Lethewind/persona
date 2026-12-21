package compat

import "testing"

func TestRecoveryAdmit(t *testing.T) {
	const self = "cred-123"
	// The mux reports patterns with the {id} wildcard, not the concrete segment.
	updatePatterns := []string{
		"POST /api/v1/hub/update/check",
		"GET /api/v1/hub/update/check/{id}",
		"POST /api/v1/hub/update",
		"POST /api/v1/hub/update/cancel",
	}
	for _, pattern := range updatePatterns {
		if allow, _ := RecoveryAdmit(CodeHubTooOld, pattern, "", self); !allow {
			t.Errorf("hub_too_old must admit %s", pattern)
		}
		if allow, _ := RecoveryAdmit(CodeAppTooOld, pattern, "", self); allow {
			t.Errorf("app_too_old must not steer %s", pattern)
		}
	}

	cases := []struct {
		name           string
		code, pattern  string
		tokenID, whoID string
		wantAllow      bool
		wantSelfList   bool
	}{
		{"hub update check", CodeHubTooOld, "POST /api/v1/hub/update/check", "", self, true, false},
		{"hub update check id", CodeHubTooOld, "GET /api/v1/hub/update/check/{id}", "a1", self, true, false},
		{"hub update apply", CodeHubTooOld, "POST /api/v1/hub/update", "", self, true, false},
		{"hub update cancel", CodeHubTooOld, "POST /api/v1/hub/update/cancel", "", self, true, false},
		{"app too old blocks update", CodeAppTooOld, "POST /api/v1/hub/update", "", self, false, false},
		{"app too old blocks check", CodeAppTooOld, "POST /api/v1/hub/update/check", "", self, false, false},

		{"self list app too old", CodeAppTooOld, SelfTokenListPattern, "", self, true, true},
		{"self list hub too old", CodeHubTooOld, SelfTokenListPattern, "", self, true, true},
		{"self revoke app too old", CodeAppTooOld, SelfTokenRevokePattern, self, self, true, false},
		{"self revoke hub too old", CodeHubTooOld, SelfTokenRevokePattern, self, self, true, false},
		{"revoke other credential denied", CodeHubTooOld, SelfTokenRevokePattern, "cred-other", self, false, false},
		{"revoke empty id denied", CodeHubTooOld, SelfTokenRevokePattern, "", self, false, false},
		{"master token cannot self revoke", CodeHubTooOld, SelfTokenRevokePattern, "", "", false, false},
		{"master token cannot self list", CodeAppTooOld, SelfTokenListPattern, "", "", false, false},
		{"master token drives hub update", CodeHubTooOld, "POST /api/v1/hub/update", "", "", true, false},
		{"master token blocked on app too old update", CodeAppTooOld, "POST /api/v1/hub/update", "", "", false, false},

		{"unrelated route denied", CodeHubTooOld, "GET /api/v1/read-settings", "", self, false, false},
		{"settings write denied", CodeAppTooOld, "PUT /api/v1/hub/update/settings", "", self, false, false},
		{"static recovery not decided here", CodeAppTooOld, "GET /api/v1/hub/recovery", "", self, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allow, selfList := RecoveryAdmit(tc.code, tc.pattern, tc.tokenID, tc.whoID)
			if allow != tc.wantAllow || selfList != tc.wantSelfList {
				t.Fatalf("RecoveryAdmit(%q,%q,%q,%q) = (%v,%v), want (%v,%v)",
					tc.code, tc.pattern, tc.tokenID, tc.whoID, allow, selfList, tc.wantAllow, tc.wantSelfList)
			}
		})
	}
}

func TestSelfTokenID(t *testing.T) {
	cases := map[string]string{
		"/api/v1/auth/tokens/abc123":    "abc123",
		"/api/v1/auth/tokens/":          "",
		"/api/v1/auth/tokens":           "",
		"/api/v1/auth/tokens/a/b":       "",
		"/api/v1/read-settings":         "",
		"/api/v1/auth/tokens/pair_xyz":  "pair_xyz",
		"/api/v1/auth/tokens/abc%2Fdef": "abc%2Fdef",
	}
	for path, want := range cases {
		if got := SelfTokenID(path); got != want {
			t.Errorf("SelfTokenID(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestIsStaticRecoveryPattern(t *testing.T) {
	for pattern := range StaticRecoveryPatterns {
		if !IsStaticRecoveryPattern(pattern) {
			t.Errorf("static set misses %q", pattern)
		}
	}
	if IsStaticRecoveryPattern("POST /api/v1/hub/update") {
		t.Error("the controlling update POST must not be in the code-independent static set")
	}
}

func TestTooOldMessageKey(t *testing.T) {
	cases := []struct {
		code, platform, want string
	}{
		{CodeAppTooOld, "ios-app", "hub-selfupdate.app_too_old"},
		{CodeHubTooOld, "android", "hub-selfupdate.hub_too_old"},
		{CodeAppTooOld, "cli", "hub-selfupdate.app_too_old_cli"},
		{CodeHubTooOld, "cli", "hub-selfupdate.hub_too_old_cli"},
		{CodeAppTooOld, "CLI", "hub-selfupdate.app_too_old_cli"},
		{CodeHubTooOld, " cli ", "hub-selfupdate.hub_too_old_cli"},
		{CodeAppTooOld, "cli/dev", "hub-selfupdate.app_too_old_cli"},
		{CodeHubTooOld, "cli/1.2.3", "hub-selfupdate.hub_too_old_cli"},
		{CodeAppTooOld, "web", "hub-selfupdate.app_too_old"},
	}
	for _, tc := range cases {
		if got := TooOldMessageKey(tc.code, tc.platform); got != tc.want {
			t.Errorf("TooOldMessageKey(%q,%q) = %q, want %q", tc.code, tc.platform, got, tc.want)
		}
	}
}
