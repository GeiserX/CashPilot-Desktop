package workerapi

import (
	"strings"
	"testing"
)

// The message for a deploy whose outcome is unknown names the product.
func TestAnUnknownDeployOutcomeNamesCashPilotClub(t *testing.T) {
	got := unknownDeployReply(502)
	if !got.Unknown || got.Status != 502 {
		t.Fatalf("unknownDeployReply(502) = %+v, want Unknown and status 502", got)
	}
	if !strings.Contains(got.Message, "CashPilotClub did not get a complete success reply") {
		t.Fatalf("message %q does not name CashPilotClub", got.Message)
	}
}
