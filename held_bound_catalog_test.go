package main

import (
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// A change the app makes on its own under a service's lock may stop the
// service, and a stop may take the service's whole stop grace. The bound on
// that change (runtime.HeldChangeBound) is longer than every grace the
// catalog asks for, with room to spare for the calls around the stop.
func TestTheHeldChangeBoundOutlastsEveryStopGrace(t *testing.T) {
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	longest, who := 0, ""
	for _, svc := range cat.List() {
		if s := runtime.StopTimeoutSeconds(svc); s > longest {
			longest, who = s, svc.Slug
		}
	}
	grace := time.Duration(longest) * time.Second
	if grace > runtime.MaxStopGrace {
		t.Errorf("%s asks for a %v stop grace, longer than runtime.MaxStopGrace (%v)", who, grace, runtime.MaxStopGrace)
	}
	if bound := runtime.HeldChangeBound(); bound < grace+time.Minute {
		t.Errorf("runtime.HeldChangeBound is %v; %s's stop grace of %v leaves it under a minute for the rest", bound, who, grace)
	}
	if longest < 300 {
		t.Fatalf("the longest stop grace in the catalog is %ds (%s); the read missed storj's 300", longest, who)
	}
}
