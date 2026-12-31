package assistantwire

import (
	"slices"
	"testing"
)

// The meeting/recording rows preserve the dependency chain and append order of the Hub functions they replace.
func TestMeetingManagerFeatureDecls(t *testing.T) {
	all := []string{
		CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingPhotos,
		CapabilityMeetingLiveView, CapabilityMeetingHighlights, CapabilityMeetingNotes,
		CapabilityMeetingEcho, CapabilityMeetingTranscription, CapabilityMeetingSpeakers,
		CapabilityRecordingDay,
	}
	wantAll := []string{
		CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingPhotos,
		CapabilityMeetingLiveView, CapabilityMeetingHighlights, CapabilityMeetingNotes,
		CapabilityMeetingEcho, CapabilityMeetingTranscription, CapabilityMeetingSpeakers,
		CapabilityRecordingDay,
	}
	got := ManagerFeatures(true, all, BeforeDefaultManager)
	if !slices.Equal(got, wantAll) {
		t.Fatalf("full set order = %v, want %v", got, wantAll)
	}
	for _, feature := range wantAll {
		if !ManagerOnlyFeature(feature) {
			t.Fatalf("%s must be manager-only", feature)
		}
	}

	for _, tc := range []struct {
		name string
		caps []string
		want []string
	}{
		{"offline", nil, nil},
		{"attendance only", []string{CapabilityMeetingAttendance}, []string{CapabilityMeetingAttendance}},
		{"conversation needs attendance", []string{CapabilityMeetingConversation}, nil},
		{
			"conversation beside attendance",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation},
		},
		{
			"photos need conversation",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingPhotos},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingPhotos},
		},
		{
			"live view needs conversation",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView},
		},
		{
			"highlights need live view",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingHighlights},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingHighlights},
		},
		{
			"notes need live view",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingNotes},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingNotes},
		},
		{
			"echo needs attendance only",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingEcho},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingEcho},
		},
		{
			"transcription needs live view",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingTranscription},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingTranscription},
		},
		{
			"speakers need transcription",
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingTranscription, CapabilityMeetingSpeakers},
			[]string{CapabilityMeetingAttendance, CapabilityMeetingConversation, CapabilityMeetingLiveView, CapabilityMeetingTranscription, CapabilityMeetingSpeakers},
		},
		{"recording day stands alone", []string{CapabilityRecordingDay}, []string{CapabilityRecordingDay}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ManagerFeatures(true, tc.caps, BeforeDefaultManager); !slices.Equal(got, tc.want) {
				t.Fatalf("= %v, want %v", got, tc.want)
			}
		})
	}

	if got := ManagerFeatures(false, all, BeforeDefaultManager); len(got) != 0 {
		t.Fatalf("disconnected manager derived %v", got)
	}
}

func TestChannelProxyPreserveManagerFeatureDecl(t *testing.T) {
	const feature = CapabilityChannelProxyPreserve
	if !ManagerOnlyFeature(feature) {
		t.Fatal("channel proxy preservation must be reserved for the default manager's hello capability")
	}
	if got := ManagerFeatures(true, []string{feature}, BeforeDefaultManager); !slices.Equal(got, []string{feature}) {
		t.Fatalf("live capable manager features = %v, want [%s]", got, feature)
	}
	for _, connected := range []bool{false, true} {
		caps := []string(nil)
		if connected {
			caps = []string{"channel_proxy_preserve_unrelated"}
		}
		if got := ManagerFeatures(connected, caps, BeforeDefaultManager); slices.Contains(got, feature) {
			t.Fatalf("connected=%t derived %s without its exact capability: %v", connected, feature, got)
		}
	}
}

// Health rows stay on the after-default anchor and are derived separately from the meeting rows.
func TestHealthManagerFeatureAnchor(t *testing.T) {
	caps := []string{CapabilityHealthIntake, CapabilityHealthTell, CapabilityHealthStrength, CapabilityHealthItems}
	got := ManagerFeatures(true, caps, AfterDefaultManager)
	if want := []string{CapabilityHealthIntake, CapabilityHealthTell, CapabilityHealthStrength, CapabilityHealthItems}; !slices.Equal(got, want) {
		t.Fatalf("health = %v, want %v", got, want)
	}
	if before := ManagerFeatures(true, caps, BeforeDefaultManager); len(before) != 0 {
		t.Fatalf("health rows must not be on the before anchor: %v", before)
	}
}
