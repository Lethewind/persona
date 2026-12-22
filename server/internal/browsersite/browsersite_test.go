package browsersite

import "testing"

func TestMatchesOriginAndWebsiteHardening(t *testing.T) {
	cases := []struct {
		name     string
		origin   string
		websites []string
		want     bool
	}{
		// Public-suffix boundary must hold even when a website starts with "www.".
		{
			name:     "www public suffix does not match bare co.uk",
			origin:   "https://co.uk",
			websites: []string{"https://www.co.uk"},
			want:     false,
		},
		{
			name:     "www public suffix does not match sibling under co.uk",
			origin:   "https://evil.co.uk",
			websites: []string{"https://www.co.uk"},
			want:     false,
		},
		{
			name:     "www private public suffix does not match bare github.io",
			origin:   "https://github.io",
			websites: []string{"https://www.github.io"},
			want:     false,
		},
		{
			name:     "www private public suffix does not match sibling under github.io",
			origin:   "https://victim.github.io",
			websites: []string{"https://www.github.io"},
			want:     false,
		},
		{
			name:     "www top-level suffix does not match bare com",
			origin:   "https://com",
			websites: []string{"https://www.com"},
			want:     false,
		},
		{
			name:     "www prefix before IP does not match IP",
			origin:   "https://203.0.113.5",
			websites: []string{"https://www.203.0.113.5"},
			want:     false,
		},
		{
			name:     "www registrable domain under co.uk still matches itself and subdomains",
			origin:   "https://www.co.uk",
			websites: []string{"https://www.co.uk"},
			want:     true,
		},
		{
			name:     "subdomain of www registrable domain under co.uk matches",
			origin:   "https://login.www.co.uk",
			websites: []string{"https://www.co.uk"},
			want:     true,
		},
		{
			name:     "bare public suffix matches itself",
			origin:   "https://co.uk",
			websites: []string{"https://co.uk"},
			want:     true,
		},
		{
			name:     "normal www website still strips www for root and subdomains",
			origin:   "https://example.com",
			websites: []string{"https://www.example.com"},
			want:     true,
		},
		{
			name:     "normal www website still matches sibling subdomain",
			origin:   "https://login.example.com",
			websites: []string{"https://www.example.com"},
			want:     true,
		},

		// Userinfo must be rejected on both origin and website entries.
		{
			name:     "origin with userinfo is rejected",
			origin:   "https://evil.example@login.example.com",
			websites: []string{"example.com"},
			want:     false,
		},
		{
			name:     "origin with empty userinfo is rejected",
			origin:   "https://:@example.com",
			websites: []string{"example.com"},
			want:     false,
		},
		{
			name:     "website with userinfo is ignored",
			origin:   "https://example.com",
			websites: []string{"https://user:pass@example.com"},
			want:     false,
		},

		// Named website ports compare numerically with the page's effective HTTPS port (443 when omitted).
		{
			name:     "origin with explicit 443 matches bare website",
			origin:   "https://login.example.com:443",
			websites: []string{"example.com"},
			want:     true,
		},
		{
			name:     "origin with explicit 443 matches unnamed http website",
			origin:   "https://login.example.com:443",
			websites: []string{"http://login.example.com"},
			want:     true,
		},
		{
			name:     "bare origin matches https website with explicit 443",
			origin:   "https://login.example.com",
			websites: []string{"https://login.example.com:443"},
			want:     true,
		},
		{
			name:     "bare origin matches www https website with explicit 443",
			origin:   "https://login.example.com",
			websites: []string{"https://www.example.com:443"},
			want:     true,
		},
		{
			name:     "bare origin matches http website naming port 443",
			origin:   "https://login.example.com",
			websites: []string{"http://login.example.com:443"},
			want:     true,
		},
		{
			name:     "bare origin does not match http website naming port 80",
			origin:   "https://login.example.com",
			websites: []string{"http://login.example.com:80"},
			want:     false,
		},
		{
			name:     "origin with explicit 443 does not match http website naming port 80",
			origin:   "https://login.example.com:443",
			websites: []string{"http://example.com:80"},
			want:     false,
		},
		{
			name:     "https origin on port 80 matches http website naming port 80",
			origin:   "https://login.example.com:80",
			websites: []string{"http://login.example.com:80"},
			want:     true,
		},
		{
			name:     "https origin on port 80 does not match unnamed http website",
			origin:   "https://login.example.com:80",
			websites: []string{"http://login.example.com"},
			want:     false,
		},
		{
			name:     "non-default port mismatch stays rejected",
			origin:   "https://login.example.com:8443",
			websites: []string{"login.example.com"},
			want:     false,
		},
		{
			name:     "matching non-default port still matches",
			origin:   "https://login.example.com:8443",
			websites: []string{"https://login.example.com:8443"},
			want:     true,
		},
		{
			name:     "invalid port 0 is rejected",
			origin:   "https://login.example.com:0",
			websites: []string{"https://login.example.com:0"},
			want:     false,
		},
		{
			name:     "invalid port above 65535 is rejected",
			origin:   "https://login.example.com:65536",
			websites: []string{"https://login.example.com:65536"},
			want:     false,
		},
		{
			name:     "empty trailing colon port on origin is rejected",
			origin:   "https://login.example.com:",
			websites: []string{"https://login.example.com"},
			want:     false,
		},

		// Trailing dot on origin and IPv6 literal canonicalization.
		{
			name:     "origin with trailing dot matches canonical website",
			origin:   "https://login.example.com.",
			websites: []string{"https://login.example.com"},
			want:     true,
		},
		{
			name:     "origin with trailing dot matches parent website",
			origin:   "https://login.example.com.",
			websites: []string{"example.com"},
			want:     true,
		},
		{
			name:     "non-canonical IPv6 origin matches canonical IPv6 website",
			origin:   "https://[2001:0DB8:0:0:0:0:0:1]",
			websites: []string{"https://[2001:db8::1]"},
			want:     true,
		},
		{
			name:     "canonical IPv6 origin matches non-canonical IPv6 website",
			origin:   "https://[2001:db8::1]",
			websites: []string{"https://[2001:0DB8:0:0:0:0:0:1]"},
			want:     true,
		},
		{
			name:     "non-canonical IPv6 origin with explicit 443 matches canonical IPv6 website",
			origin:   "https://[2001:0DB8:0:0:0:0:0:1]:443",
			websites: []string{"https://[2001:db8::1]"},
			want:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Matches(tc.origin, tc.websites); got != tc.want {
				t.Errorf("Matches(%q, %q) = %v, want %v", tc.origin, tc.websites, got, tc.want)
			}
		})
	}
}
