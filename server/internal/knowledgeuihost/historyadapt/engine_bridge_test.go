package historyadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"regexp"
	"time"
)

var machineLoad = regexp.MustCompile(`"(IOFullAvg10|IOSomeAvg10|CPUSomeAvg10|LoadPerCPU)":[-+.0-9eE]+`)

// withoutMachineLoad zeroes the test machine's own load in a pressure answer and leaves every other byte as it came,
// so what an answer must not carry still reaches the checks and the engine. The clock here is simulated: a round
// yielding to real load would spin until the machine happens to go idle.
func withoutMachineLoad(data []byte) []byte {
	if !bytes.Contains(data, []byte(`"LoadPerCPU":`)) { // only a pressure answer has the four; the pattern is slow on large pages under -race
		return data
	}
	return machineLoad.ReplaceAll(data, []byte(`"$1":0`))
}

type smokeProgram struct {
	*pairProgram
	calls, peak, bytes int
	ipc                time.Duration
	forbidden          []string
}

func (p *smokeProgram) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://program"+path, bytes.NewReader(withoutMachineLoad(data)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	wire, err := httputil.DumpRequestOut(req, true)
	if err != nil {
		return "", err
	}
	for _, marker := range p.forbidden {
		if bytes.Contains(wire, []byte(marker)) {
			return "", errors.New("private data in request")
		}
	}
	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, frameLimit+1))
	p.ipc += time.Since(start)
	p.peak = max(p.peak, len(data), len(raw))
	p.calls++
	p.bytes += len(data) + len(raw)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	*out.(*json.RawMessage) = raw
	return "", err
}
