package hubrelay

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestRejectsAmbiguousAuthorizationHeaders(t *testing.T) {
	const (
		knownTok  = "pext_known"
		forgedTok = "pext_forged"
		proofKey  = "k"
	)
	var mu sync.Mutex
	var hits int
	var gotAuth, gotProof, gotURI string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		hits++
		gotAuth = r.Header.Get("Authorization")
		gotProof = r.Header.Get(extwire.HeaderManagerProof)
		gotURI = r.URL.RequestURI()
		mu.Unlock()
	}))
	defer hub.Close()

	h, err := Handler(Options{
		Hub:      hub.URL,
		Manager:  "work",
		ProofKey: proofKey,
		Knows:    func(tok string) bool { return tok == knownTok },
	})
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(h)
	defer relay.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}

	reset := func() {
		mu.Lock()
		hits = 0
		gotAuth, gotProof, gotURI = "", "", ""
		mu.Unlock()
	}

	rejectedWireCases := []struct {
		name  string
		path  string
		auths []string
	}{
		{
			name:  "two_distinct_bearer_headers",
			path:  "/api/v1/machines",
			auths: []string{"Bearer " + knownTok, "Bearer " + forgedTok},
		},
		{
			name:  "two_identical_bearer_headers",
			path:  "/api/v1/machines",
			auths: []string{"Bearer " + knownTok, "Bearer " + knownTok},
		},
		{
			name:  "empty_authorization_header_with_query_token",
			path:  "/api/v1/machines?token=" + knownTok,
			auths: []string{""},
		},
		{
			name:  "bare_bearer_header_with_query_token",
			path:  "/api/v1/machines?token=" + knownTok,
			auths: []string{"Bearer"},
		},
		{
			name:  "non_bearer_header_with_query_token",
			path:  "/api/v1/machines?token=" + knownTok,
			auths: []string{"Basic dXNlcjpwYXNz"},
		},
	}

	for _, tc := range rejectedWireCases {
		t.Run("wire/"+tc.name, func(t *testing.T) {
			reset()
			req, err := http.NewRequest(http.MethodGet, relay.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range tc.auths {
				req.Header.Add("Authorization", v)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", res.StatusCode)
			}
			mu.Lock()
			seen := hits
			mu.Unlock()
			if seen != 0 {
				t.Fatalf("hub received %d request(s) for ambiguous Authorization header", seen)
			}
		})
	}

	// Direct ServeHTTP tests cover untrimmed spaces/tabs after "Bearer " that HTTP/1.1 wire parsing strips.
	rejectedDirectCases := []struct {
		name string
		auth string
	}{
		{name: "bearer_single_space", auth: "Bearer "},
		{name: "bearer_whitespace_only", auth: "Bearer   \t"},
	}
	for _, tc := range rejectedDirectCases {
		t.Run("direct/"+tc.name, func(t *testing.T) {
			reset()
			req := httptest.NewRequest(http.MethodGet, "http://relay.local/api/v1/machines?token="+knownTok, nil)
			req.Header.Set("Authorization", tc.auth)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			mu.Lock()
			seen := hits
			mu.Unlock()
			if seen != 0 {
				t.Fatalf("hub received %d request(s) for malformed %q header", seen, tc.auth)
			}
		})
	}

	t.Run("single_valid_bearer_header", func(t *testing.T) {
		reset()
		req, err := http.NewRequest(http.MethodGet, relay.URL+"/api/v1/machines", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+knownTok)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", res.StatusCode)
		}
		mu.Lock()
		seen, auth, proofHdr, uri := hits, gotAuth, gotProof, gotURI
		mu.Unlock()
		if seen != 1 || auth != "Bearer "+knownTok {
			t.Fatalf("hits=%d auth=%q, want 1 and %q", seen, auth, "Bearer "+knownTok)
		}
		proof, err := extwire.ParseProof(proofHdr)
		if err != nil || !proof.Valid(proofKey, http.MethodGet, uri, knownTok) {
			t.Fatalf("invalid manager proof %q (err=%v)", proofHdr, err)
		}
	})

	t.Run("query_token_without_authorization_header", func(t *testing.T) {
		reset()
		req, err := http.NewRequest(http.MethodGet, relay.URL+"/api/v1/machines?token="+knownTok, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", res.StatusCode)
		}
		mu.Lock()
		seen, auth, proofHdr, uri := hits, gotAuth, gotProof, gotURI
		mu.Unlock()
		if seen != 1 || auth != "" {
			t.Fatalf("hits=%d auth=%q, want 1 and empty", seen, auth)
		}
		proof, err := extwire.ParseProof(proofHdr)
		if err != nil || !proof.Valid(proofKey, http.MethodGet, uri, knownTok) {
			t.Fatalf("invalid manager proof %q (err=%v)", proofHdr, err)
		}
	})
}

func TestAmbiguousAndValidAuthConcurrentUnderRace(t *testing.T) {
	const (
		knownTok  = "pext_known"
		forgedTok = "pext_forged"
		proofKey  = "k"
	)
	var mu sync.Mutex
	var hubAuths [][]string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		hubAuths = append(hubAuths, append([]string(nil), r.Header.Values("Authorization")...))
		mu.Unlock()
	}))
	defer hub.Close()

	h, err := Handler(Options{
		Hub:      hub.URL,
		Manager:  "work",
		ProofKey: proofKey,
		Knows:    func(tok string) bool { return tok == knownTok },
	})
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(h)
	defer relay.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}

	const workers = 16
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			// Valid request (including Connection: Authorization)
			reqOK, err := http.NewRequest(http.MethodGet, relay.URL+"/api/v1/machines?token=pext_other", nil)
			if err != nil {
				t.Errorf("worker %d build valid req: %v", idx, err)
				return
			}
			reqOK.Header.Set("Authorization", "Bearer "+knownTok)
			reqOK.Header.Set("Connection", "Authorization")
			resOK, err := client.Do(reqOK)
			if err != nil {
				t.Errorf("worker %d valid req: %v", idx, err)
				return
			}
			resOK.Body.Close()
			if resOK.StatusCode != http.StatusOK {
				t.Errorf("worker %d valid status = %d, want 200", idx, resOK.StatusCode)
			}

			// Ambiguous duplicate Authorization headers
			reqBad, err := http.NewRequest(http.MethodGet, relay.URL+"/api/v1/machines", nil)
			if err != nil {
				t.Errorf("worker %d build bad req: %v", idx, err)
				return
			}
			reqBad.Header.Add("Authorization", "Bearer "+knownTok)
			reqBad.Header.Add("Authorization", "Bearer "+forgedTok)
			resBad, err := client.Do(reqBad)
			if err != nil {
				t.Errorf("worker %d bad req: %v", idx, err)
				return
			}
			resBad.Body.Close()
			if resBad.StatusCode != http.StatusUnauthorized {
				t.Errorf("worker %d ambiguous status = %d, want 401", idx, resBad.StatusCode)
			}
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(hubAuths) != workers {
		t.Fatalf("hub saw %d requests, want %d", len(hubAuths), workers)
	}
	for i, hdrs := range hubAuths {
		if len(hdrs) != 1 || hdrs[0] != "Bearer "+knownTok {
			t.Fatalf("hub request %d Authorization headers = %q, want [Bearer %s]", i, hdrs, knownTok)
		}
	}
}
