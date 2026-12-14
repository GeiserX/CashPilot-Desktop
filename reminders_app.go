package main

import (
	"errors"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/obligations"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The dashboard's "Money waiting" panel: reminders before a provider writes off
// your earnings (internal/obligations, a port of the web app's #814).

// reminderNow is the clock the reminders read. A variable so a test can pin "today".
var reminderNow = time.Now

// RemindersView is what the Money waiting panel shows.
type RemindersView struct {
	// Joined is true while this computer is joined to a CashPilot server. The
	// server owns the reminders then, so Items stays empty and the panel says so.
	Joined    bool   `json:"joined"`
	ServerURL string `json:"serverUrl"`
	// Unknown is true when the check failed. It is never shown as an all-clear.
	Unknown bool                `json:"unknown"`
	Items   []obligations.Item  `json:"items"`
	Muted   []obligations.Muted `json:"muted"`
}

// remindersServer reports whether this computer is joined to a CashPilot server,
// and that server's URL. Joined is a.joined() (Mode follower): the server collects the
// earnings then, so it is the one that knows the balances the reminders read. It
// reads the saved config again first, so a join or a switch that the other
// process (the window or the background helper) saved holds here too. The URL is
// only for the panel's note.
func (a *App) remindersServer() (joined bool, serverURL string) {
	a.refreshConfig()
	if !a.joined() {
		return false, ""
	}
	return true, strings.TrimRight(strings.TrimSpace(a.cfg.Config().UpstreamURL), "/")
}

// reminders evaluates the panel for GetAppState. An error is logged and shown as
// Unknown, so the rest of the dashboard still loads.
func (a *App) reminders(snap eligibility) RemindersView {
	view, err := a.remindersViewWith(snap)
	if err != nil {
		log.Printf("reminders: could not check: %v", err)
	}
	return view
}

func (a *App) remindersView() (RemindersView, error) {
	return a.remindersViewWith(a.eligibility())
}

// remindersViewWith is the panel from snap, the snapshot the caller's other
// surfaces read (GetAppState shares one read with the cards and the bell).
func (a *App) remindersViewWith(snap eligibility) (RemindersView, error) {
	view := RemindersView{Items: []obligations.Item{}, Muted: []obligations.Muted{}}
	if joined, server := a.remindersServer(); joined {
		view.Joined, view.ServerURL = true, server
		return view, nil
	}
	ev, _, err := a.evaluateReminders(reminderNow(), snap)
	if err != nil {
		view.Unknown = true
		return view, err
	}
	view.Items, view.Muted = ev.Items, ev.Muted
	return view, nil
}

// GetReminders returns the Money waiting panel.
func (a *App) GetReminders() (RemindersView, error) {
	if err := a.ready(); err != nil {
		return RemindersView{}, err
	}
	return a.remindersView()
}

// ReminderAction marks a reminder done, snoozes it for days (1 or 7), or mutes or
// unmutes it (Mute; rule "*" is every reminder of the service).
// occurrence "" matches the reminder's current occurrence.
func (a *App) ReminderAction(slug, rule, action, occurrence string, days int) (RemindersView, error) {
	if err := a.ready(); err != nil {
		return RemindersView{}, err
	}
	if joined, _ := a.remindersServer(); joined {
		return RemindersView{}, errors.New(i18n.T("go.app.reminders.joined"))
	}
	svc, ok := a.catalog.Get(slug)
	if !ok {
		return RemindersView{}, obligations.ErrUnknownReminder
	}
	now := reminderNow()
	ev, state, err := a.evaluateReminders(now, a.eligibility())
	if err != nil {
		return RemindersView{}, err
	}
	change, err := obligations.Decide(svc, ev, state[obligations.Key{Slug: slug, Rule: rule}], rule, action, occurrence, days, now)
	if err != nil {
		return RemindersView{}, err
	}
	if err := a.store.SetObligationAction(slug, rule, change.DoneFor, change.DoneAt, change.SnoozedUntil, change.Muted); err != nil {
		return RemindersView{}, err
	}
	return a.remindersView()
}

// evaluateReminders evaluates every reminder now and stores the clock starts seen
// for the first time. The panel calls it on each read, so there is no cache to go
// stale and nothing to restore after a restart.
func (a *App) evaluateReminders(now time.Time, snap eligibility) (obligations.Evaluation, map[obligations.Key]obligations.State, error) {
	rows, err := a.store.ListObligationState()
	if err != nil {
		return obligations.Evaluation{}, nil, err
	}
	state := make(map[obligations.Key]obligations.State, len(rows))
	for _, r := range rows {
		state[obligations.Key{Slug: r.Slug, Rule: r.Rule}] = obligations.State{
			AnchorAt: r.AnchorAt, AnchorCensored: r.AnchorCensored, DoneFor: r.DoneFor,
			DoneAt: r.DoneAt, SnoozedUntil: r.SnoozedUntil, Muted: r.Muted,
		}
	}
	facts, accounts, err := a.reminderFacts(snap)
	if err != nil {
		return obligations.Evaluation{}, nil, err
	}
	// Anchors belong to the account whose readings started the clock. A (service,
	// rule) with no account anchor yet keeps the pre-account value above; once any
	// account has one, an account without its own starts with none.
	anchors, err := a.store.ListObligationAnchors()
	if err != nil {
		return obligations.Evaluation{}, nil, err
	}
	scoped := map[obligations.Key]bool{}
	for _, an := range anchors {
		scoped[obligations.Key{Slug: an.Slug, Rule: an.Rule}] = true
	}
	for key := range scoped {
		st := state[key]
		st.AnchorAt, st.AnchorCensored = "", false
		state[key] = st
	}
	for _, an := range anchors {
		if an.AccountID != accounts[an.Slug] {
			continue
		}
		key := obligations.Key{Slug: an.Slug, Rule: an.Rule}
		st := state[key]
		st.AnchorAt, st.AnchorCensored = an.AnchorAt, an.AnchorCensored
		state[key] = st
	}
	// The rules' ids and dates are the same in every language; only their title,
	// loss and how-to text are translated, and the panel shows those.
	ev := obligations.Evaluate(a.catalog.Localized(a.catalog.List(), i18n.Current()), facts, state, now)
	// A reminder of a referral provider not surely in use (removed with a balance
	// left, or unknown) keeps its text and loses its link.
	for i := range ev.Items {
		if svc, ok := a.catalog.Get(ev.Items[i].Slug); ok && !snap.linkShown(svc) {
			ev.Items[i].URL = ""
		}
	}
	for _, anchor := range ev.Anchors {
		if err := a.store.SetObligationAccountAnchor(anchor.Slug, anchor.Rule, accounts[anchor.Slug], anchor.At, anchor.Censored); err != nil {
			return obligations.Evaluation{}, nil, err
		}
	}
	return ev, state, nil
}

// deadlineNotifications puts each fixed-date reminder of the panel in the
// notification bell, from its first warning until the date passes, as the web
// app's bell does. Done, Snooze and Mute in Money waiting hide it there
// too, because it is the panel's own item. While joined the panel is empty: the
// server owns the reminders and its own bell shows them.
func deadlineNotifications(view RemindersView) []Notification {
	var out []Notification
	for _, item := range view.Items {
		if item.Closes == "" {
			continue
		}
		// The panel's levels (render/reminders.ts): fail on the date itself or
		// past it, warn within 7 days (the last safe day included), else info.
		level := "info"
		switch {
		case item.Stage == "overdue" || item.Stage == obligations.Closing:
			level = "error"
		case item.DaysLeft != nil && *item.DaysLeft <= 7:
			level = "warning"
		}
		// On the date itself the safe day is behind it: no "due by yesterday".
		message := i18n.T("go.app.notify.deadline.message", "due", item.Due, "closes", item.Closes)
		if item.Stage == obligations.Closing {
			message = i18n.T("go.app.notify.deadline.closing", "closes", item.Closes)
		}
		reminder := item
		out = append(out, Notification{
			Level:    level,
			Title:    i18n.T("go.app.notify.deadline.title", "name", item.Name, "title", item.Title),
			Message:  message,
			Reminder: &reminder,
		})
	}
	return out
}

// eligibility is one read of what this computer uses: the in-use decision every
// surface reads. GetAppState takes one per read and shares it with the reminders,
// so the cards, the bell and Money waiting never judge different reads. A referral
// provider's account links show only for a slug in inUse, its referral signup only
// for a slug surely not in use (state false); a slug an input could not decide is
// unknown (state nil) and shows neither.
type eligibility struct {
	inUse   map[string]bool
	unknown map[string]bool
	// allUnknown: a read every slug depends on failed, so every slug not in
	// inUse is unknown.
	allUnknown bool
	// money: in use, or holding a balance above 0 even after a removal. The
	// reminders and their inactivity clocks read it; the links never do.
	money map[string]bool
	// balances: the DailyBalances rows that decided holding/money, carried so
	// reminderFacts builds facts from the exact same read without rescanning.
	balances []store.DailyBalance
	// err is the first read that failed, for the panels that say "could not check".
	err error
}

// state is true (in use), false (surely not) or nil (unknown).
func (e eligibility) state(slug string) *bool {
	yes, no := true, false
	switch {
	case e.inUse[slug]:
		return &yes
	case e.allUnknown || e.unknown[slug]:
		return nil
	default:
		return &no
	}
}

// linkShown reports whether an account link of svc may show: always for a
// provider without a referral link, else only while it is surely in use.
func (e eligibility) linkShown(svc catalog.Service) bool {
	return !catalog.HasReferralLink(svc) || e.inUse[svc.Slug]
}

func (e eligibility) sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for slug := range set {
		out = append(out, slug)
	}
	sort.Strings(out)
	return out
}

// eligibilityInputs holds the raw per-read facts that decideEligibility turns
// into one link/reminder snapshot.
type eligibilityInputs struct {
	running        map[string]bool
	holding        map[string]bool
	configured     map[string]bool
	removed        map[string]bool
	removedUnknown bool
	unknown        map[string]bool
	allUnknown     bool
	missingAccount map[string]bool
	groups         map[string][]string
	err            error
}

// decideEligibility applies the single precedence order for every path, group
// expansion included:
//   - Links: full-read failure (all unknown) > removed > read failure (unknown)
//     > in use (running, account or balance, with account fields present) > not in use.
//   - Reminders/money: a balance keeps its reminder even when the service is
//     removed, its account fields were cleared, or its links are hidden.
func decideEligibility(in eligibilityInputs) eligibility {
	e := eligibility{
		inUse:      map[string]bool{},
		unknown:    map[string]bool{},
		money:      map[string]bool{},
		allUnknown: in.allUnknown,
		err:        in.err,
	}

	// Reminders/money: a balance always keeps its reminder.
	for slug := range in.holding {
		e.money[slug] = true
	}
	for slug := range in.running {
		if !in.missingAccount[slug] && !in.unknown[slug] {
			e.money[slug] = true
		}
	}
	for slug := range in.configured {
		if !in.removed[slug] && !in.missingAccount[slug] && !in.unknown[slug] {
			e.money[slug] = true
		}
	}

	// A full-read failure stops all positive eligibility: every link is unknown.
	if in.allUnknown {
		return e
	}

	isRemoved := func(slug string) bool {
		return in.removed[slug] && !in.running[slug]
	}
	isUnknown := func(slug string, candidateInUse bool) bool {
		if in.unknown[slug] {
			return true
		}
		return in.removedUnknown && !in.running[slug] && (candidateInUse || in.configured[slug] || in.holding[slug])
	}

	// One link precedence rule for direct facts and group expansion alike:
	// removed > read failure (unknown) > in use > not in use.
	decideLink := func(slug string, candidateInUse, candidateUnknown bool) {
		switch {
		case isRemoved(slug):
			delete(e.inUse, slug)
			delete(e.unknown, slug)
		case candidateUnknown || isUnknown(slug, candidateInUse):
			delete(e.inUse, slug)
			e.unknown[slug] = true
		case candidateInUse && !in.missingAccount[slug]:
			e.inUse[slug] = true
			delete(e.unknown, slug)
		}
	}

	candidates := map[string]bool{}
	for _, set := range []map[string]bool{in.running, in.configured, in.holding, in.unknown} {
		for slug := range set {
			candidates[slug] = true
		}
	}
	for slug := range candidates {
		decideLink(slug, in.running[slug] || in.configured[slug] || in.holding[slug], false)
	}

	for _, members := range in.groups {
		groupUsed, groupUnknown := false, false
		for _, slug := range members {
			groupUsed = groupUsed || e.inUse[slug]
			groupUnknown = groupUnknown || e.unknown[slug]
		}
		if !groupUsed && !groupUnknown {
			continue
		}
		for _, slug := range members {
			decideLink(slug, e.inUse[slug] || groupUsed, e.unknown[slug] || (!groupUsed && groupUnknown))
		}
	}

	return e
}

// eligibility reads every input of the in-use decision once and decides it. In
// use: deployed here, run by a worker or phone that reports to this computer and
// is online, with saved credentials (a service collected without being deployed
// here), or holding a balance above 0. A removal (store.MarkRemoved) beats the
// credentials and the balance: the links follow the removal, while the balance
// still drives the reminders (money). A node that runs before it is on an account
// (referral.account_fields, MystNodes) is in use only once every account field is
// saved. Services on one provider account (referral.account_group) are in use
// together. A read that fails never means "not in use": it makes the slugs it
// decides unknown.
func (a *App) eligibility() eligibility {
	in := eligibilityInputs{
		running:        map[string]bool{},
		holding:        map[string]bool{},
		configured:     map[string]bool{},
		removed:        map[string]bool{},
		unknown:        map[string]bool{},
		missingAccount: map[string]bool{},
		groups:         a.accountGroups(),
	}
	fail := func(err error, all bool) {
		if in.err == nil {
			in.err = err
		}
		if all {
			in.allUnknown = true
		}
	}
	if deployments, err := a.store.Deployments(); err != nil {
		fail(err, true)
	} else {
		for _, d := range deployments {
			in.running[d.Slug] = true
		}
	}
	if devices, err := a.store.FleetDevices(); err != nil {
		fail(err, true)
	} else {
		for _, d := range devices {
			if store.EffectiveFleetStatus(d.Status, d.LastSeen, fleetOfflineAfterFor(d.Kind)) != "online" {
				continue
			}
			for _, slug := range d.Services {
				in.running[slug] = true
			}
		}
	}
	var balances []store.DailyBalance
	if rows, err := a.store.DailyBalances(a.retentionDays() + 1); err != nil {
		fail(err, true)
	} else {
		balances = rows
		// The latest reading of each account: DailyBalances is oldest first.
		latest := map[string]float64{}
		for _, b := range balances {
			latest[b.Platform] = b.Balance
		}
		for slug, balance := range latest {
			if balance > 0 {
				in.holding[slug] = true
			}
		}
	}
	// Read removals before credentials. For a removed service that no longer runs
	// here, credentials decide nothing: a removal wins for links, and its balance
	// keeps money without them. So its obsolete, possibly unreadable blob is never
	// read and cannot poison reminders.
	if removed, err := a.store.RemovedSlugs(); err != nil {
		fail(err, false)
		in.removedUnknown = true
	} else {
		in.removed = removed
	}
	if withCredentials, err := a.store.CredentialSlugs(); err != nil {
		fail(err, true)
	} else {
		for _, slug := range withCredentials {
			if in.removed[slug] && !in.running[slug] {
				continue
			}
			credentials, err := a.store.GetCredentials(slug)
			if err != nil {
				fail(err, false)
				in.unknown[slug] = true
				continue
			}
			// As on the web, only a complete credential set counts.
			if a.credsConfigured(slug, credentials) {
				in.configured[slug] = true
			}
		}
	}
	checked := map[string]bool{}
	for _, set := range []map[string]bool{in.running, in.configured, in.holding} {
		for slug := range set {
			checked[slug] = true
		}
	}
	for slug := range checked {
		if !a.needsAccountFields(slug) || (in.removed[slug] && !in.running[slug]) {
			continue
		}
		on, err := a.onAccount(slug)
		if err != nil {
			fail(err, false)
			in.unknown[slug] = true
		} else if !on {
			in.missingAccount[slug] = true
		}
	}
	snap := decideEligibility(in)
	snap.balances = balances
	return snap
}

func (a *App) needsAccountFields(slug string) bool {
	if a.catalog == nil {
		return false
	}
	svc, ok := a.catalog.Get(slug)
	return ok && len(svc.Referral.AccountFields) > 0
}

// accountGroups maps referral.account_group to its catalog slugs.
func (a *App) accountGroups() map[string][]string {
	groups := map[string][]string{}
	if a.catalog == nil {
		return groups
	}
	for _, svc := range a.catalog.List() {
		if group := strings.TrimSpace(svc.Referral.AccountGroup); group != "" {
			groups[group] = append(groups[group], svc.Slug)
		}
	}
	return groups
}

// onAccount reports whether slug is on its account: true when its catalog names
// no account fields, else only when every one is saved. An unknown name never
// counts as saved.
func (a *App) onAccount(slug string) (bool, error) {
	if a.catalog == nil {
		return true, nil
	}
	svc, ok := a.catalog.Get(slug)
	if !ok || len(svc.Referral.AccountFields) == 0 {
		return true, nil
	}
	credentials, err := a.store.GetCredentials(slug)
	if err != nil {
		return false, err
	}
	for _, name := range svc.Referral.AccountFields {
		key := collectors.AccountFieldKey(slug, name)
		if key == "" || strings.TrimSpace(credentials[key]) == "" {
			return false, nil
		}
	}
	return true, nil
}

// reminderFacts is what the engine needs for every catalog service this computer
// uses or holds a balance at (eligibility.money). It also returns the account of
// each service's latest reading. A snapshot with a failed read is "could not check".
func (a *App) reminderFacts(snap eligibility) (map[string]obligations.Facts, map[string]string, error) {
	if snap.err != nil {
		return nil, nil, snap.err
	}
	inUse := snap.money

	// One reading per day per account, oldest first, from successful reads only.
	byPlatform := map[string][]store.DailyBalance{}
	for _, b := range snap.balances {
		byPlatform[b.Platform] = append(byPlatform[b.Platform], b)
	}

	slugs := make([]string, 0, len(inUse))
	for slug := range inUse {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	out := map[string]obligations.Facts{}
	// The account of each service's latest reading, which owns its reminder anchors.
	accounts := map[string]string{}
	for _, slug := range slugs {
		svc, ok := a.catalog.Get(slug)
		if !ok || !obligations.InUse(svc) {
			continue
		}
		f := obligations.Facts{Collected: a.collectors != nil && a.collectors.Supports(slug)}
		if days := byPlatform[slug]; len(days) > 0 {
			latest := days[len(days)-1]
			accounts[slug] = latest.AccountID
			balance, currency := latest.Balance, strings.ToUpper(latest.Currency)
			f.Balance, f.Currency = &balance, currency
			f.BalanceUSD = a.toUSD(balance, currency)
			f.Minimum = a.minimumIn(svc.Cashout, currency)
			for _, d := range days {
				if d.AccountID != latest.AccountID || d.PoolAddressHash != latest.PoolAddressHash || !strings.EqualFold(d.Currency, currency) {
					continue
				}
				if day, ok := obligations.ParseDay(d.Day); ok {
					f.Readings = append(f.Readings, obligations.Reading{Day: day, Balance: d.Balance})
				}
			}
			// Payouts only for a service with a clock rule, as on the web.
			if hasClock(svc) {
				payouts, err := a.store.ListPayouts(slug)
				if err != nil {
					return nil, nil, err
				}
				for _, p := range payouts {
					if day, ok := obligations.ParseDay(p.PaidOn); ok {
						f.Payouts = append(f.Payouts, day)
					}
				}
			}
		}
		out[slug] = f
	}
	return out, accounts, nil
}

func hasClock(svc catalog.Service) bool {
	for _, r := range svc.Obligations {
		if r.When.Since != "" {
			return true
		}
	}
	return false
}

func (a *App) toUSD(amount float64, currency string) *float64 {
	if currency == "USD" {
		return &amount
	}
	if a.exchange == nil {
		return nil
	}
	if usd, ok := a.exchange.ToUSD(amount, currency); ok {
		return &usd
	}
	return nil
}

// minimumIn is the provider minimum in the balance's unit, nil when unknown. The
// catalog declares it in the unit the provider pays out in, which is not always
// the unit the collector reports. Desktop reads an undocumented minimum as 0, so 0
// is unknown here, as it is on the earnings card.
func (a *App) minimumIn(cash catalog.Cashout, currency string) *float64 {
	minimum := cash.MinAmount
	if minimum <= 0 {
		return nil
	}
	declared := strings.ToUpper(strings.TrimSpace(cash.Currency))
	if declared == "" || currency == "" || declared == currency {
		return &minimum
	}
	if a.exchange == nil {
		return nil
	}
	if v, ok := a.exchange.ToDisplay(minimum, declared, currency); ok {
		return &v
	}
	return nil
}
