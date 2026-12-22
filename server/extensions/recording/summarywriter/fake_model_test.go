package summarywriter_test

import (
	"context"
	"errors"
	"sync"

	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// modelCall records one model invocation.
type modelCall struct {
	Purpose string
	System  string
	User    string
	MaxTok  int
}

// fakeModel is a scripted ModelCompleter. Each call pops the next response for
// its purpose; when responses run out it returns a default. Errors can be
// injected per call count.
type fakeModel struct {
	mu                sync.Mutex
	calls             []modelCall
	responses         map[string][]string
	errors            map[string][]error
	defaultResp       string
	defaultForPurpose map[string]string
}

func newFakeModel() *fakeModel {
	return &fakeModel{responses: map[string][]string{}, errors: map[string][]error{}, defaultResp: `{}`,
		defaultForPurpose: map[string]string{}}
}

func (m *fakeModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, modelCall{Purpose: purpose, System: system, User: user, MaxTok: maxTokens})
	if errs := m.errors[purpose]; len(errs) > 0 {
		e := errs[0]
		m.errors[purpose] = errs[1:]
		return nil, e
	}
	if resps := m.responses[purpose]; len(resps) > 0 {
		r := resps[0]
		m.responses[purpose] = resps[1:]
		return []byte(r), nil
	}
	if d := m.defaultForPurpose[purpose]; d != "" {
		return []byte(d), nil
	}
	return []byte(m.defaultResp), nil
}

func (m *fakeModel) Calls() []modelCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]modelCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *fakeModel) setResponse(purpose, resp string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responses[purpose] = append(m.responses[purpose], resp)
}

func (m *fakeModel) setError(purpose string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.errors[purpose] = append(m.errors[purpose], err)
}

// fakeNotifier records delivery events.
type fakeNotifier struct {
	mu             sync.Mutex
	minutesWritten []sw.MinutesWrittenEvent
	minutesFailed  []sw.MinutesFailedEvent
	recapWritten   []sw.DayRecapWrittenEvent
	took           []string
	pushErr        error
}

func (n *fakeNotifier) onMinutesWritten(_ context.Context, e sw.MinutesWrittenEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.minutesWritten = append(n.minutesWritten, e)
}

func (n *fakeNotifier) onMinutesFailed(_ context.Context, e sw.MinutesFailedEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.minutesFailed = append(n.minutesFailed, e)
}

func (n *fakeNotifier) onRecapWritten(_ context.Context, e sw.DayRecapWrittenEvent) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recapWritten = append(n.recapWritten, e)
	// A partial delivery reports the channels that accepted together with the
	// error, exactly as the host hook does.
	took := append([]string(nil), n.took...)
	if n.pushErr != nil {
		return took, n.pushErr
	}
	return took, nil
}

var errFakePush = errors.New("push channel down")
