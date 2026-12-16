// Package health answers a question the container runtime cannot: is this service
// actually EARNING, as distinct from merely running?
//
// Desktop's status column is built from the container's own state, which is computed
// from starts, stops and crashes. A service that has produced nothing for a month
// still shows a green "running" pill, because from the runtime's point of view
// nothing is wrong. "It runs but earns nothing" is the most common complaint in this
// whole product category, and container state is structurally incapable of seeing it.
//
// So this is a SEPARATE verdict, deliberately. A service can be a perfectly healthy
// container and a dead producer, and collapsing the two hides exactly the case the
// user cares about. It ports the idea from the web sibling's app/producer_state.py.
//
// Two signals feed it, and they are the two Desktop can actually observe:
//
//   - Log signals — the per-service regexes declared in the service catalog
//     (docker.health_signals). Service-specific knowledge lives in the catalog, never
//     here, and for the catalogued services with no earnings collector this is the
//     only signal there is.
//   - Restart loops — a container whose restart policy has started it again at least
//     twice and that is "restarting" or up for less than two minutes now (Looping)
//     spends most of its life starting up rather than working. That is the runtime's
//     own answer at the moment of asking, never a tally kept here, and never the
//     '%_error' events: most of those are a user action that failed, and counting them
//     would accuse a healthy service of looping because the user clicked Deploy three
//     times while the container runtime was off. Only when the runtime could not be
//     asked does a deployment row's "restarting" still count.
//
// What is NOT here matters just as much. There is no "producing" verdict: nothing
// Desktop can see from a container proves money moved, and a green "earning" badge
// that means "we found no problem" is the false confidence this package exists to
// remove. The worst answer is a confident one we cannot support, so anything we
// could not check says so.
package health

import (
	"regexp"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// State is a producer verdict. "Earning" is not among them, and that is the point: no
// signal here can prove it.
type State string

const (
	// StateNotChecked means we have no basis for a claim either way: the container is
	// not running, its service declares no log signals, its logs could not be read, or
	// they were read and showed nothing known. Not a clean bill of health.
	StateNotChecked State = "not-checked"
	// StateIdle means a declared signal says the service is up but doing no paid work.
	StateIdle State = "idle"
	// StateFailing means a declared signal says it is broken, or it is restart-looping.
	StateFailing State = "failing"
	// StateAccountDisabled means the provider refuses to run the client: its last
	// finished run printed an account_disabled signal. Restarting cannot help, and
	// only the provider can turn the account back on.
	StateAccountDisabled State = catalog.SignalAccountDisabled
)

// rank orders the verdicts worst-last, so combining signals keeps the most serious
// one. Failing beats idle: a log line saying "login failed" is a concrete, actionable
// diagnosis, whereas idleness is only an observation. Both beat not-checked, which is
// the absence of a finding rather than a finding.
var rank = map[State]int{StateNotChecked: 0, StateIdle: 1, StateFailing: 2, StateAccountDisabled: 3}

// NotEarning reports whether this verdict is a positive finding that the service is
// running without earning. StateNotChecked is deliberately false: we did not find it
// healthy, we found nothing.
func (s State) NotEarning() bool {
	return s == StateIdle || s == StateFailing || s == StateAccountDisabled
}

// Container states, as both Docker and Podman report them.
const (
	containerRunning    = "running"
	containerRestarting = "restarting"
)

// maxLogChars caps how much of the log tail a pattern is matched against. Go's regexp
// runs in time linear in the input, so a hostile catalog pattern cannot hang the app,
// but there is no reason to scan a megabyte of history to answer "what is it doing
// now" either.
const maxLogChars = 200_000

// Report is the producer verdict for one service, ready to hand to the UI. Reasons is
// what the user is shown; it is populated for every state, including not-checked,
// because "why don't you know?" is the first question a bare "not checked" provokes.
type Report struct {
	Slug    string   `json:"slug"`
	State   State    `json:"state"`
	Reasons []string `json:"reasons"`
	// Looping says the runtime keeps starting its first copy again (see Looping),
	// so Needs attention can list the loop once, from this same answer.
	Looping bool `json:"looping,omitempty"`
	// Why names what the reasons say explains the loop: the key of its written
	// explanation, the provider's refusal, or "" for nothing yet. It is not sent to
	// the window, which reads the sentence in Reasons; the restart watch compares it
	// with what the window last drew (see Loops).
	Why string `json:"-"`
}

// Input is everything Assess is allowed to reason from, gathered by the caller.
type Input struct {
	Slug string
	// ContainerState is the runtime's own word for the container: "running",
	// "restarting", "exited", "created". An EMPTY string means we could not ask,
	// which is not the same claim as "it is stopped" — telling a user their service
	// is down when we simply could not look sends them to restart something that is
	// probably up.
	ContainerState string
	// Native says this service runs as a supervised process on the user's own
	// machine rather than in a container. The catalog's signals live under its
	// docker: stanza and their explanations are written about a container -- the
	// mysterium one tells the user to redeploy a container that, here, does not
	// exist -- so they are not matched against a native process's logs.
	Native bool
	// Signals are the log patterns this service's catalog entry declares. None is the
	// normal case: most services declare none, and that makes them not-checked rather
	// than fine.
	Signals []catalog.HealthSignal
	// Logs is the recent log tail. LogsRead says whether reading them actually worked,
	// because an empty string is both "the read failed" and "the service is quiet",
	// and only one of those is worth telling the user about.
	Logs     string
	LogsRead bool
	// WindowHits are the windowed signals that held at their last check.
	WindowHits []Hit
	// Refusal is the explanation of the account_disabled signal the last finished
	// run printed, or "" when none did (see MatchRefusal).
	Refusal string
	// RunKnown says ContainerState is the runtime's answer now, read for the
	// container the deployment row names, rather than the row's own older word.
	// Looping says the runtime keeps starting the container again (see Looping).
	// LastExit is what kind of error the one run read for it printed last, or ""
	// when it printed none, or no single run could be read. Only the kind is kept:
	// the line itself is the third-party program's and can hold a token, a password
	// or a wallet's recovery phrase, so it never leaves classifyExit. LastRunEnded
	// says that run has ended, so its error is why it stopped; else it is the
	// current run, still running, and its error is only something it printed.
	RunKnown     bool
	Looping      bool
	LastExit     ExitCause
	LastRunEnded bool
}

// Hit is one declared signal that was found in the logs.
type Hit struct {
	Pattern string
	Means   string
	State   State
}

// MatchSignals returns the declared signals whose pattern appears in the logs. An
// invalid regex is skipped rather than fatal: a typo in one service's catalog entry
// must not break the verdict for every other service.
func MatchSignals(logs string, signals []catalog.HealthSignal) []Hit {
	if logs == "" || len(signals) == 0 {
		return nil
	}
	haystack := logs
	if len(haystack) > maxLogChars {
		haystack = haystack[len(haystack)-maxLogChars:]
	}
	var hits []Hit
	for _, signal := range signals {
		// A windowed signal is judged over hours of logs (windowed.go); on the
		// tail, one failed attempt with its fix out of view says nothing.
		// An account_disabled signal is judged on the last finished run only
		// (MatchRefusal): an old refusal still in a running container's log says
		// nothing about now.
		if signal.Pattern == "" || IsWindowed(signal) || isRefusal(signal) {
			continue
		}
		// (?i): the catalog's patterns are matched case-insensitively, as the web
		// sibling does, because log capitalisation is not a stable contract.
		re, err := regexp.Compile("(?i)" + signal.Pattern)
		if err != nil || !re.MatchString(haystack) {
			continue
		}
		hits = append(hits, Hit{
			Pattern: signal.Pattern,
			Means:   meansOrDefault(signal.Means),
			State:   signalState(signal.State),
		})
	}
	return hits
}

// refusalChars is how much of a finished run's log a refusal is looked for in. The
// provider's refusal is the last thing the client prints before it exits.
const refusalChars = 4096

func isRefusal(s catalog.HealthSignal) bool { return s.State == catalog.SignalAccountDisabled }

// declaresRefusal reports whether any signal is an account_disabled one, so a
// healthy fleet costs no extra log read.
func declaresRefusal(signals []catalog.HealthSignal) bool {
	for _, s := range signals {
		if isRefusal(s) {
			return true
		}
	}
	return false
}

// MatchRefusal returns the explanation of the first account_disabled signal found
// at the end of a finished run's log, or "". The text is searched as a whole, never
// line by line: pawns-cli prints "user is disabled" with no newline on every start.
func MatchRefusal(logs string, signals []catalog.HealthSignal) string {
	if logs == "" {
		return ""
	}
	if len(logs) > refusalChars {
		logs = logs[len(logs)-refusalChars:]
	}
	for _, s := range signals {
		if !isRefusal(s) || s.Pattern == "" {
			continue
		}
		re, err := regexp.Compile("(?i)" + s.Pattern)
		if err == nil && re.MatchString(logs) {
			return meansOrDefault(s.Means)
		}
	}
	return ""
}

// meansOrDefault is the explanation shown to the user, falling back to something true
// but vague when the catalog entry left it out. A matched pattern with no explanation
// is still worth surfacing; silently dropping it would hide a real finding.
func meansOrDefault(means string) string {
	if m := strings.TrimSpace(collapseSpace(means)); m != "" {
		return m
	}
	return i18n.T("go.health.matchedDefault")
}

// collapseSpace folds the newlines and runs of spaces that YAML folded scalars leave
// in a multi-line means: into single spaces, so the text fits a one-line tooltip.
func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// signalState maps a catalog state word onto a verdict. The loader keeps only
// "failing", "idle" and "account_disabled", and the last never reaches here (it is
// MatchRefusal's); anything else (including empty) is read as failing, which is the
// schema's own default and the safer way to be wrong — under-reporting a real failure
// is the mistake that costs money.
func signalState(state string) State {
	if strings.EqualFold(strings.TrimSpace(state), string(StateIdle)) {
		return StateIdle
	}
	return StateFailing
}

// Assess combines the available signals into one verdict for one service.
func Assess(in Input) Report {
	// The provider refused the client. Whether the container is now restarting,
	// stopped or briefly up, that is the one cause, and it is not ours to fix.
	if in.Refusal != "" {
		r := report(in.Slug, StateAccountDisabled, in.Refusal)
		if in.Looping {
			r.Looping, r.Why = true, in.Refusal
		}
		return r
	}
	switch {
	case in.ContainerState == "":
		return report(in.Slug, StateNotChecked,
			i18n.T("go.health.stateUnknown"))
	case in.ContainerState != containerRunning && in.ContainerState != containerRestarting:
		return report(in.Slug, StateNotChecked, i18n.T("go.health.notRunning"))
	}

	state := StateNotChecked
	var reasons []string
	add := func(s State, reason string) {
		if rank[s] > rank[state] {
			state = s
		}
		reasons = append(reasons, reason)
	}

	// A container the runtime keeps starting again is starting up far more than it is
	// working, whatever its logs say. When the runtime could not be asked, the row's
	// "restarting" is the only word there is, and it still counts.
	var why string
	if in.Looping || (!in.RunKnown && in.ContainerState == containerRestarting) {
		add(StateFailing, i18n.T("go.health.restarting"))
		if in.Looping {
			if key := explanationKey(in.LastExit, in.LastRunEnded); key != "" {
				add(StateFailing, i18n.T(key))
				why = key
			}
		}
	}

	switch {
	case in.Native:
		add(StateNotChecked, i18n.T("go.health.native"))
	case len(in.Signals) == 0:
		add(StateNotChecked, i18n.T("go.health.noSignals"))
	case !in.LogsRead:
		add(StateNotChecked, i18n.T("go.health.logsUnread"))
		for _, hit := range in.WindowHits {
			add(hit.State, hit.Means)
		}
	default:
		hits := append(MatchSignals(in.Logs, in.Signals), in.WindowHits...)
		for _, hit := range hits {
			add(hit.State, hit.Means)
		}
		if len(hits) == 0 {
			// Not a pass. The patterns only cover the problems somebody has seen
			// before, so their absence is the absence of evidence.
			add(StateNotChecked, i18n.T("go.health.noHits"))
		}
	}

	return Report{Slug: in.Slug, State: state, Reasons: reasons, Looping: in.Looping, Why: why}
}

func report(slug string, state State, reason string) Report {
	return Report{Slug: slug, State: state, Reasons: []string{reason}}
}

// ExitCause is the kind of error a run printed last. Each one has two written
// explanations: go.health.exit.<cause> for a run that ended, and
// go.health.running.<cause> for the current run; the run's own words are never shown.
type ExitCause string

const (
	// ExitLogin: the provider refused the sign-in (a wrong email or password).
	ExitLogin ExitCause = "login"
	// ExitRateLimited: the provider refuses sign-ins for now, after too many.
	ExitRateLimited ExitCause = "rateLimited"
	// ExitNetwork: it could not reach the provider's servers.
	ExitNetwork ExitCause = "network"
	// ExitOther: an error none of the above describes.
	ExitOther ExitCause = "other"
)

// errorLine finds a line a program prints when it gives up: a word such as panic,
// fatal or error, followed by a colon or a space so that a file name (errors.go) or a
// method (.Error(...)) in a stack trace does not count.
var errorLine = regexp.MustCompile(`(?i)(^|[^a-z])(panic|fatal|error|err|failed|failure|invalid|denied|refused|unauthori[sz]ed|forbidden)([:\s]|$)`)

// exitCauses are tried in order on a run's last error line. A rate limit comes first:
// its message also speaks of sign-ins ("too many recent sign-in attempts").
var exitCauses = []struct {
	cause   ExitCause
	pattern *regexp.Regexp
}{
	{ExitRateLimited, regexp.MustCompile(`(?i)(^|[^0-9])429([^0-9]|$)|too many (requests|attempts|recent|login|sign)|rate.?limit`)},
	{ExitLogin, regexp.MustCompile(`(?i)(invalid|wrong|incorrect|bad) (user|username|e-?mail|password|credentials?|login)|(authentication|auth|login|sign-?in) (failed|refused|rejected)|unauthori[sz]ed|(^|[^0-9])401([^0-9]|$)|invalid_grant`)},
	{ExitNetwork, regexp.MustCompile(`(?i)no such host|connection refused|network is unreachable|i/o timeout|dial tcp|tls handshake|timed out`)},
}

// explanationKey is the key of the written explanation of cause, or "" for none. A
// run that ended is explained as the cause of its exit. The current run is still
// running, so its error caused no exit: it is only reported as printed while running,
// since a brief refusal followed by a good connection is no reason to blame one. Each
// key is spelled out so the key check finds it.
func explanationKey(cause ExitCause, ended bool) string {
	if ended {
		switch cause {
		case ExitLogin:
			return "go.health.exit.login"
		case ExitRateLimited:
			return "go.health.exit.rateLimited"
		case ExitNetwork:
			return "go.health.exit.network"
		case ExitOther:
			return "go.health.exit.other"
		}
		return ""
	}
	switch cause {
	case ExitLogin:
		return "go.health.running.login"
	case ExitRateLimited:
		return "go.health.running.rateLimited"
	case ExitNetwork:
		return "go.health.running.network"
	case ExitOther:
		return "go.health.running.other"
	}
	return ""
}

// classifyExit returns the kind of the last error line of a run's log, or "" when it
// printed none. Indented lines are stack frames and are skipped.
func classifyExit(logs string) ExitCause {
	lines := strings.Split(logs, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimRight(lines[i], "\r ")
		if line == "" || line[0] == ' ' || line[0] == '\t' || !errorLine.MatchString(line) {
			continue
		}
		for _, c := range exitCauses {
			if c.pattern.MatchString(line) {
				return c.cause
			}
		}
		return ExitOther
	}
	return ""
}
