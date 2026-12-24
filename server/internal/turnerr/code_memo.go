package turnerr

import (
	"strings"
	"sync"
)

// The manager classifies the turn error of every listed session each time it decorates the list, several times a second,
// and the same few texts stay there for days. Classifying one runs some twenty patterns over it.

const (
	codeMemoTexts = 512     // as many texts as are kept; a full memo starts over
	codeMemoBytes = 8 << 10 // a longer text is classified each time rather than kept
)

// codeMemo keeps what a pure classification said of the texts it was asked about.
type codeMemo struct {
	mu    sync.Mutex
	codes map[string]string
}

var turnErrorCodes codeMemo

func (m *codeMemo) of(text string, classify func(string) string) string {
	if len(text) > codeMemoBytes {
		return classify(text)
	}
	m.mu.Lock()
	code, ok := m.codes[text]
	m.mu.Unlock()
	if ok {
		return code
	}
	code = classify(text)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.codes == nil || len(m.codes) >= codeMemoTexts {
		m.codes = map[string]string{}
	}
	m.codes[strings.Clone(text)] = code // not the larger text it may be a part of
	return code
}
