package meetingroom_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
)

// hostSettings is deliberately outside the meetingroom package: it proves the
// Settings interface can be implemented with only exported names.
type hostSettings struct{}

func (hostSettings) MainChat(context.Context) (meetingroom.MainChat, error) {
	return meetingroom.MainChat{Machine: "m", Session: "s"}, nil
}

func (hostSettings) GuardPolicy(context.Context) meetingroom.GuardPolicy {
	return meetingroom.GuardPolicy{Quiet: time.Minute, Limit: time.Hour}
}

var _ meetingroom.Settings = hostSettings{}

type hostFinder struct{}

func (hostFinder) FindFollowup(context.Context, string, string, string) (meetingroom.FollowupLocation, bool, error) {
	return meetingroom.FollowupLocation{}, false, nil
}

var _ meetingroom.FollowupFinder = hostFinder{}

func TestExportedAliasesCoverHostFacingTypes(t *testing.T) {
	svc := meetingroom.New(
		meetingroom.WithSettings(hostSettings{}),
		meetingroom.WithFollowupFinder(hostFinder{}),
	)
	if svc == nil {
		t.Fatal("nil service")
	}

	var compare meetingroom.MachineComparer = func(a, b string) bool { return a == b }
	if !compare("a", "a") {
		t.Fatal("comparator")
	}

	in := meetingroom.RoomLookInput{Attending: true}
	var out meetingroom.RoomLookDecision = meetingroom.DecideRoomLook(in, time.Now())
	if !out.Start || out.NextState != "starting" {
		t.Fatalf("decision = %+v", out)
	}

	var guardIn meetingroom.GuardInput
	var guardOut meetingroom.GuardResult
	var cfg meetingroom.Config
	_ = guardIn
	_ = guardOut
	_ = cfg
}
