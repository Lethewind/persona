package docwriter_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

func TestAddArtifactImageOnMatchedExistingUsesExistingAssetID(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	png := tinyPNG(t)

	cases := []struct {
		name         string
		initial      docwriter.ArtifactInput
		imageUpsert  docwriter.ArtifactInput
		wantExisting string
		incomingID   string
	}{
		{
			name: "matched_by_share_id",
			initial: docwriter.ArtifactInput{
				ID:               "art-share-existing",
				Kind:             materialalgo.ArtifactImage,
				Source:           materialalgo.ArtifactSourceMagicShare,
				ShareID:          "share-42",
				UnreadableReason: "pending download",
			},
			imageUpsert: docwriter.ArtifactInput{
				ID:        "art-share-incoming",
				Kind:      materialalgo.ArtifactImage,
				Source:    materialalgo.ArtifactSourceMagicShare,
				ShareID:   "share-42",
				ImageData: png,
			},
			wantExisting: "art-share-existing",
			incomingID:   "art-share-incoming",
		},
		{
			name: "matched_by_canonical_url",
			initial: docwriter.ArtifactInput{
				ID:     "art-url-existing",
				Kind:   materialalgo.ArtifactLink,
				Source: materialalgo.ArtifactSourceChat,
				URL:    "https://example.com/slides/deck/",
			},
			imageUpsert: docwriter.ArtifactInput{
				ID:        "art-url-incoming",
				Kind:      materialalgo.ArtifactDoc,
				Source:    materialalgo.ArtifactSourceMagicShare,
				URL:       "HTTPS://EXAMPLE.COM/slides/deck#page=1",
				ImageData: png,
			},
			wantExisting: "art-url-existing",
			incomingID:   "art-url-incoming",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, err := svc.AddArtifact(ctx, testDomain, tc.initial)
			if err != nil {
				t.Fatalf("initial AddArtifact: %v", err)
			}
			if !created.Created || created.Artifact.HasImage {
				t.Fatalf("initial outcome = %+v, want created without image", created)
			}

			merged, err := svc.AddArtifact(ctx, testDomain, tc.imageUpsert)
			if err != nil {
				t.Fatalf("image upsert AddArtifact: %v", err)
			}
			if merged.Created || !merged.Changed || !merged.Material {
				t.Fatalf("merged outcome = %+v, want updated material", merged)
			}
			if merged.N != created.N {
				t.Fatalf("merged N = %d, want existing N %d", merged.N, created.N)
			}
			if string(merged.Artifact.ID) != tc.wantExisting {
				t.Fatalf("stored artifact ID = %q, want %q", merged.Artifact.ID, tc.wantExisting)
			}
			if !merged.Artifact.HasImage {
				t.Fatal("stored artifact HasImage = false, want true")
			}

			ownerAsset := kbdoc.AssetID("dw-art-" + artifactHashForTest(tc.wantExisting))
			if got := st.assetData(did(testDomain), ownerAsset); !bytes.Equal(got, png) {
				t.Fatalf("asset under existing artifact ID %q missing or mismatched (len=%d, want %d)", ownerAsset, len(got), len(png))
			}

			orphanAsset := kbdoc.AssetID("dw-art-" + artifactHashForTest(tc.incomingID))
			if got := st.assetData(did(testDomain), orphanAsset); len(got) != 0 {
				t.Fatalf("unexpected orphaned asset written under incoming ID %q (len=%d)", orphanAsset, len(got))
			}
		})
	}
}

func TestUpdateArtifactMissingRecordingReturnsErrNotFound(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)

	missingID := "00000000-0000-4000-8000-000000000099"
	if _, err := svc.UpdateArtifact(ctx, missingID, 1, docwriter.ArtifactUpdate{Title: "updated"}); !errors.Is(err, docwriter.ErrNotFound) {
		t.Fatalf("UpdateArtifact on missing recording want ErrNotFound, got %v", err)
	}
}
