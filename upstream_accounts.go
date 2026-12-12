package main

import (
	"context"
	"log"
	"path/filepath"
	"slices"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
	"github.com/GeiserX/CashPilot-Desktop/internal/upstream"
)

// Run only on confirmed heartbeats advertising account support. A server
// upgrade or a new close after unlink/rejoin bypasses the legacy URL marker.
func (a *App) pushAccountHistory(ctx context.Context, client *upstream.Client, serverURL, clientID, workerKey, revision string) {
	// The helper and window must not race to replace the same day's close.
	release, ok := filelock.Acquire(ctx, filepath.Join(a.cfg.DataDir(), "account-import.lock"), 0)
	if !ok {
		return
	}
	defer release()
	target := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	balances, through, err := a.store.PendingAccountBalances(target, clientID, upstreamHistoryDays)
	if err != nil {
		log.Printf("upstream: reading account balances: %v", err)
		return
	}
	if through == 0 {
		return
	}
	for _, batch := range upstream.ChunkReadings(historyReadings(balances), upstream.ImportChunk) {
		current, err := a.cfg.Pairing()
		if err != nil || current.Suspended || current.Revision != revision || ctx.Err() != nil {
			return
		}
		resp, err := client.Import(ctx, target, workerKey, upstream.ImportPayload{ClientID: clientID, Readings: batch})
		if a.suspendRefusedPairing(revision, serverURL, err) {
			return
		}
		if err != nil {
			log.Printf("upstream: account history import: %v", err)
			return
		}
		// Unknown slugs are reported once per provider, even for many days.
		// They must not block subsequent batches for supported providers.
		skipped := 0
		for _, reading := range batch {
			if slices.Contains(resp.Skipped, reading.Slug) {
				skipped++
			}
		}
		if skipped > 0 {
			log.Printf("upstream: server skipped %d account readings for unknown providers", skipped)
		}
		if resp.Status != "ok" || resp.Imported+skipped != len(batch) {
			log.Printf("upstream: account history incomplete (%d of %d), retaining for retry", resp.Imported, len(batch))
			return
		}
	}
	if err := a.store.ConfirmAccountBalances(target, clientID, through); err != nil {
		log.Printf("upstream: recording account import: %v", err)
	}
}
