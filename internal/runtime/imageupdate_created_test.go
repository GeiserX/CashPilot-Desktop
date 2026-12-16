package runtime

import (
	"testing"
	"time"
)

func TestImageCreatedReadsDockerTimeAndZeroOtherwise(t *testing.T) {
	want := time.Date(2026, 12, 10, 8, 30, 1, 123456789, time.UTC)
	if got := imageCreated("2026-12-10T08:30:01.123456789Z"); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, s := range []string{"", "yesterday"} {
		if got := imageCreated(s); !got.IsZero() {
			t.Fatalf("imageCreated(%q) = %v, want zero", s, got)
		}
	}
}
