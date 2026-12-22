package iphone

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func rrHeader(name string, t dnsmessage.Type) dnsmessage.ResourceHeader {
	return dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: t, Class: dnsmessage.ClassINET, TTL: 120}
}

func response(t *testing.T, answers, additionals []dnsmessage.Resource) []byte {
	t.Helper()
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true, Authoritative: true}, Answers: answers, Additionals: additionals}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const testInstance = "Phone One._remotepairing._tcp.local."

func fullResponse(t *testing.T, identifier string, port uint16, a4 [4]byte, a6 [16]byte) []byte {
	t.Helper()
	return response(t,
		[]dnsmessage.Resource{{Header: rrHeader(ServiceType, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)}}},
		[]dnsmessage.Resource{
			{Header: rrHeader(testInstance, dnsmessage.TypeSRV), Body: &dnsmessage.SRVResource{Port: port, Target: dnsmessage.MustNewName("phone-one.local.")}},
			{Header: rrHeader(testInstance, dnsmessage.TypeTXT), Body: &dnsmessage.TXTResource{TXT: []string{"identifier=" + identifier, "authTag=tag-of-" + identifier, "ver=1"}}},
			{Header: rrHeader("phone-one.local.", dnsmessage.TypeAAAA), Body: &dnsmessage.AAAAResource{AAAA: a6}},
			{Header: rrHeader("phone-one.local.", dnsmessage.TypeA), Body: &dnsmessage.AResource{A: a4}},
		})
}

func TestCacheAssemblesService(t *testing.T) {
	c := newCache()
	ll := netip.MustParseAddr("fe80::1").As16()
	if !c.add(fullResponse(t, "ABC-123", 49152, [4]byte{192, 0, 2, 10}, ll), "en0") {
		t.Fatal("response not taken")
	}
	got := c.services()
	if len(got) != 1 {
		t.Fatalf("services = %+v", got)
	}
	s := got[0]
	if s.Port != 49152 || s.Host != "phone-one.local." || s.Identifier() != "ABC-123" || s.AuthTag() != "tag-of-ABC-123" || !s.usable() {
		t.Fatalf("service = %+v", s)
	}
	want := []netip.Addr{netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("fe80::1%en0")}
	if len(s.Addrs) != 2 || s.Addrs[0] != want[0] || s.Addrs[1] != want[1] {
		t.Fatalf("addrs = %v, want %v (IPv4 first, link-local with its zone)", s.Addrs, want)
	}
	if len(c.missing()) != 0 {
		t.Fatalf("nothing missing, asked %v", c.missing())
	}
}

func TestCacheDropsLinkLocalWithoutZone(t *testing.T) {
	c := newCache()
	c.add(fullResponse(t, "X", 1, [4]byte{192, 0, 2, 11}, netip.MustParseAddr("fe80::2").As16()), "")
	if s := c.services(); len(s[0].Addrs) != 1 || !s[0].Addrs[0].Is4() {
		t.Fatalf("addrs = %v", s[0].Addrs)
	}
}

func TestCacheAsksForWhatIsMissing(t *testing.T) {
	c := newCache()
	c.add(response(t, []dnsmessage.Resource{{Header: rrHeader(ServiceType, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)}}}, nil), "")
	qs := c.missing()
	types := map[dnsmessage.Type]bool{}
	for _, q := range qs {
		types[q.Type] = true
		if q.Class&(1<<15) == 0 {
			t.Errorf("%v asked without the unicast-response bit", q)
		}
	}
	if !types[dnsmessage.TypeSRV] || !types[dnsmessage.TypeTXT] {
		t.Fatalf("missing() = %v", qs)
	}
	if c.services()[0].usable() {
		t.Fatal("a service without address, port and TXT can't be used")
	}
}

func TestCacheIgnoresQueries(t *testing.T) {
	q, _ := packQuery([]dnsmessage.Question{question(ServiceType, dnsmessage.TypePTR)})
	if newCache().add(q, "") {
		t.Fatal("a query (someone else's) was taken as a response")
	}
}

func TestFindPhoneAsksTheBridgeOncePerAdvertisement(t *testing.T) {
	other := Service{Instance: "a", Port: 1, TXT: map[string]string{"identifier": "1", "authtag": "x"}, Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
	mine := Service{Instance: "b", Port: 2, TXT: map[string]string{"identifier": "2", "authtag": "TAG-1"}, Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.2")}}
	incomplete := Service{Instance: "c", TXT: map[string]string{"identifier": "3", "authtag": "TAG-1"}}
	var asked []string
	match := func(_ context.Context, path string, s Service) (bool, error) {
		asked = append(asked, s.Instance)
		return s.AuthTag() == "TAG-1" && path == "/rec", nil
	}
	stoppedEarly := false
	browse := func(ctx context.Context, wait time.Duration, done func([]Service) bool) ([]Service, error) {
		if done([]Service{other, incomplete}) || done([]Service{other, incomplete}) {
			t.Fatal("no match yet")
		}
		stoppedEarly = done([]Service{other, incomplete, mine})
		return []Service{other, incomplete, mine}, nil
	}
	got, err := findPhone(context.Background(), browse, match, "/rec")
	if err != nil || got == nil || got.Instance != "b" || !stoppedEarly {
		t.Fatalf("findPhone = %+v, %v (stopped early: %v)", got, err, stoppedEarly)
	}
	if strings.Join(asked, ",") != "a,b" {
		t.Fatalf("asked %v: once per usable advertisement", asked)
	}
	// None matches, and the bridge fails: its error is the reason.
	match = func(context.Context, string, Service) (bool, error) { return false, errors.New("bridge broke") }
	if got, err := findPhone(context.Background(), browse, match, "/rec"); got != nil || err == nil {
		t.Fatalf("findPhone = %+v, %v", got, err)
	}
}

func TestBrowseResolvesThreeStagePTRSRVA(t *testing.T) {
	if q, err := newQuerier(); err == nil {
		hasIf := len(q.ifs) > 0
		q.close()
		if !hasIf {
			t.Skip("no non-loopback multicast interface available")
		}
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origV4, origV6 := mdnsV4, mdnsV6
	mdnsV4 = pc.LocalAddr().(*net.UDPAddr)
	mdnsV6 = nil
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(func() {
		_ = pc.Close()
		wg.Wait()
		mdnsV4, mdnsV6 = origV4, origV6
	})

	// Responder answers each DNS-SD stage with only the requested record type (no unsolicited Additionals):
	// PTR -> SRV + TXT -> A.
	go func() {
		defer wg.Done()
		buf := make([]byte, 9000)
		for {
			n, src, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || q.Header.Response {
				continue
			}
			var answers []dnsmessage.Resource
			for _, qu := range q.Questions {
				name := strings.ToLower(qu.Name.String())
				switch {
				case qu.Type == dnsmessage.TypePTR && name == ServiceType:
					answers = append(answers, dnsmessage.Resource{
						Header: rrHeader(ServiceType, dnsmessage.TypePTR),
						Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)},
					})
				case qu.Type == dnsmessage.TypeSRV && name == strings.ToLower(testInstance):
					answers = append(answers, dnsmessage.Resource{
						Header: rrHeader(testInstance, dnsmessage.TypeSRV),
						Body:   &dnsmessage.SRVResource{Port: 49152, Target: dnsmessage.MustNewName("phone-one.local.")},
					})
				case qu.Type == dnsmessage.TypeTXT && name == strings.ToLower(testInstance):
					answers = append(answers, dnsmessage.Resource{
						Header: rrHeader(testInstance, dnsmessage.TypeTXT),
						Body:   &dnsmessage.TXTResource{TXT: []string{"identifier=ABC-123", "authTag=tag-of-ABC-123"}},
					})
				case qu.Type == dnsmessage.TypeA && name == "phone-one.local.":
					answers = append(answers, dnsmessage.Resource{
						Header: rrHeader("phone-one.local.", dnsmessage.TypeA),
						Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 10}},
					})
				}
			}
			if len(answers) == 0 {
				continue
			}
			resp := dnsmessage.Message{Header: dnsmessage.Header{Response: true, Authoritative: true}, Answers: answers}
			if b, err := resp.Pack(); err == nil {
				_, _ = pc.WriteTo(b, src)
			}
		}
	}()

	got, err := Browse(context.Background(), 500*time.Millisecond, func(svcs []Service) bool {
		return len(svcs) == 1 && svcs[0].usable()
	})
	if err != nil {
		t.Fatalf("Browse error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("services = %+v, want 1", got)
	}
	s := got[0]
	wantAddr := netip.MustParseAddr("192.0.2.10")
	if !s.usable() || s.Port != 49152 || s.Host != "phone-one.local." || len(s.Addrs) != 1 || s.Addrs[0] != wantAddr {
		t.Fatalf("service = %+v, want usable service with addr %v", s, wantAddr)
	}
}

func TestQuerierBrowseThreeStageAndDeduplication(t *testing.T) {
	const instTwo = "Phone Two._remotepairing._tcp.local."
	q := &querier{c: newCache(), got: make(chan struct{}, 1)}
	inject := func(answers ...dnsmessage.Resource) {
		if q.c.add(response(t, answers, nil), "") {
			select {
			case q.got <- struct{}{}:
			default:
			}
		}
	}

	var rounds [][]dnsmessage.Question
	send := func(qs []dnsmessage.Question) {
		rounds = append(rounds, append([]dnsmessage.Question(nil), qs...))
		var answers []dnsmessage.Resource
		for _, qu := range qs {
			name := strings.ToLower(qu.Name.String())
			switch {
			case qu.Type == dnsmessage.TypePTR && name == ServiceType:
				answers = append(answers,
					dnsmessage.Resource{Header: rrHeader(ServiceType, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)}},
					dnsmessage.Resource{Header: rrHeader(ServiceType, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(instTwo)}},
				)
			case qu.Type == dnsmessage.TypeSRV && name == strings.ToLower(testInstance):
				answers = append(answers, dnsmessage.Resource{Header: rrHeader(testInstance, dnsmessage.TypeSRV), Body: &dnsmessage.SRVResource{Port: 49152, Target: dnsmessage.MustNewName("shared-host.local.")}})
			case qu.Type == dnsmessage.TypeSRV && name == strings.ToLower(instTwo):
				answers = append(answers, dnsmessage.Resource{Header: rrHeader(instTwo, dnsmessage.TypeSRV), Body: &dnsmessage.SRVResource{Port: 49153, Target: dnsmessage.MustNewName("shared-host.local.")}})
			case qu.Type == dnsmessage.TypeTXT && name == strings.ToLower(testInstance):
				answers = append(answers, dnsmessage.Resource{Header: rrHeader(testInstance, dnsmessage.TypeTXT), Body: &dnsmessage.TXTResource{TXT: []string{"identifier=ID-1", "authTag=TAG-1"}}})
			case qu.Type == dnsmessage.TypeTXT && name == strings.ToLower(instTwo):
				answers = append(answers, dnsmessage.Resource{Header: rrHeader(instTwo, dnsmessage.TypeTXT), Body: &dnsmessage.TXTResource{TXT: []string{"identifier=ID-2", "authTag=TAG-2"}}})
			case qu.Type == dnsmessage.TypeA && name == "shared-host.local.":
				answers = append(answers, dnsmessage.Resource{Header: rrHeader("shared-host.local.", dnsmessage.TypeA), Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 20}}})
			}
		}
		if len(answers) > 0 {
			inject(answers...)
		}
	}

	got, err := q.browse(context.Background(), 20*time.Millisecond, func(svcs []Service) bool {
		return len(svcs) == 2 && svcs[0].usable() && svcs[1].usable()
	}, send)
	if err != nil {
		t.Fatalf("browse error: %v", err)
	}
	if len(rounds) != 3 {
		t.Fatalf("rounds = %d, want 3 (PTR -> SRV/TXT -> A/AAAA): %+v", len(rounds), rounds)
	}
	if len(rounds[2]) != 2 {
		t.Fatalf("round 3 questions = %v, want 2 deduplicated questions (A and AAAA for shared-host.local.)", rounds[2])
	}
	wantAddr := netip.MustParseAddr("192.0.2.20")
	if len(got) != 2 || !got[0].usable() || !got[1].usable() || got[0].Addrs[0] != wantAddr || got[1].Addrs[0] != wantAddr {
		t.Fatalf("services = %+v, want both usable with %v", got, wantAddr)
	}
}

func TestQuerierBrowseSkipsThirdRoundWhenNothingNewUnlocked(t *testing.T) {
	q := &querier{c: newCache(), got: make(chan struct{}, 1)}
	var rounds int
	send := func(qs []dnsmessage.Question) {
		rounds++
		if rounds == 1 {
			q.c.add(response(t, []dnsmessage.Resource{{
				Header: rrHeader(ServiceType, dnsmessage.TypePTR),
				Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)},
			}}, nil), "")
			select {
			case q.got <- struct{}{}:
			default:
			}
		}
		// Round 2 SRV/TXT gets no answer; Round 3 must not re-ask the same unanswered questions.
	}

	got, err := q.browse(context.Background(), 12*time.Millisecond, nil, send)
	if err != nil {
		t.Fatalf("browse error: %v", err)
	}
	if rounds != 2 {
		t.Fatalf("rounds = %d, want 2 (no duplicate 3rd round when nothing new was unlocked)", rounds)
	}
	if len(got) != 1 || got[0].usable() {
		t.Fatalf("services = %+v", got)
	}
}

func TestQuerierBrowseStopsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	q := &querier{c: newCache(), got: make(chan struct{}, 1)}
	var rounds int
	send := func(qs []dnsmessage.Question) {
		rounds++
		q.c.add(response(t, []dnsmessage.Resource{{
			Header: rrHeader(ServiceType, dnsmessage.TypePTR),
			Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(testInstance)},
		}}, nil), "")
		cancel()
	}

	got, err := q.browse(ctx, 20*time.Millisecond, nil, send)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got != nil {
		t.Fatalf("services = %+v, want nil on cancel", got)
	}
	if rounds != 1 {
		t.Fatalf("rounds = %d, want 1 (must not send follow-up after context cancellation)", rounds)
	}
}
