package meetingbook

import (
	"context"
	"testing"
)

type recordingTranscriberFake struct {
	install string
	refs    []string
}

func (f *recordingTranscriberFake) TranscriptionInstall(ref string) string {
	f.refs = append(f.refs, ref)
	return f.install
}

func TestTranscriptionTargetUsesCurrentInstallationIdentity(t *testing.T) {
	transcribers := &recordingTranscriberFake{install: "install-current"}
	p := newRecordingPorts(nil, nil, nil, nil, func(context.Context) (string, string, error) {
		return "transcribe.example", "transcribe.example|install-stale", nil
	}, transcribers)
	ref, install, err := p.HostTranscriptionTarget(context.Background())
	if err != nil || ref != "transcribe.example" || install != "install-current" {
		t.Fatalf("target = %q, %q, %v", ref, install, err)
	}
	if len(transcribers.refs) != 1 || transcribers.refs[0] != ref {
		t.Fatalf("installation lookups = %v, want only %q", transcribers.refs, ref)
	}

	p.transcribers = nil
	if _, _, err := p.HostTranscriptionTarget(context.Background()); err == nil {
		t.Fatal("missing transcribers must fail closed")
	}
}

func TestTranscriptionTargetRejectsMissingInstall(t *testing.T) {
	p := newRecordingPorts(nil, nil, nil, nil, func(context.Context) (string, string, error) {
		return "transcribe.example", "", nil
	}, &recordingTranscriberFake{})
	if _, install, err := p.HostTranscriptionTarget(context.Background()); err == nil || install != "" {
		t.Fatalf("empty installation pin = %q, %v; want fail-closed error", install, err)
	}
}
