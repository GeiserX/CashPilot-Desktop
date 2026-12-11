// Package preflight answers one question before a deploy runs: what, on THIS
// machine, will stop this service earning?
//
// The catalog shows one generic earnings range per service. A user cannot tell,
// before deploying, whether a service will work at all in their situation — and
// several will not. They find out weeks later, when it has earned nothing.
//
// This is the Go port of the web repository's app/preflight.py, and it keeps that
// module's two rules:
//
//   - Informed consent, not a nanny. Where the answer is "this will earn nothing
//     for you", say so plainly and let the deploy proceed. No finding blocks.
//     The one block is not a finding: with no engine to run the service on
//     (Input.RuntimeGap) the deploy cannot happen, and the report says so.
//   - Never imply a check we did not run. Desktop cannot see how fast its internet
//     connection is or how much disk is free, and it knows what kind of
//     connection it is on only when IP checks scored this computer's line from
//     the local lists (Input.Line). Requirements that depend on what it cannot
//     see are reported as unverified preconditions in the user's own words, never
//     as a pass, and everything unknown is listed by name.
//
// Three things are deliberately NOT a straight copy of the web module, because on a
// desktop they would be wrong:
//
//   - The web module warns when the SAME service is already deployed on the same
//     worker, treating it as a second instance. Desktop deploys one container per
//     service (cashpilot-<slug>), so redeploying a service replaces it. Firing "a
//     second instance earns nothing" there would warn every user who simply
//     re-deploys, which is the false alarm this whole feature exists to avoid.
//   - The web module can confirm that two workers leave through the same public
//     address and states a documented per-IP conflict as fact. Desktop knows the
//     names and services of the other machines in the fleet but not their egress,
//     so the same conflict is reported as something to check, conditional on the
//     machines sharing one connection. A warning we cannot stand behind is stated
//     as a question, never as a verdict.
//   - The web module swaps in the per-architecture image on deploy (arch.image_for),
//     so an entry with image_by_arch really does run everywhere it declares. Desktop
//     deploys docker.image and nothing else, so on a CPU that has an override the
//     image the user actually gets is the x86-64 one. This module reports what is
//     deployed today, not what the catalog could offer: counting the override as a
//     pass would promise a build nobody will ever pull. When the deploy path learns
//     to pick the override, this finding goes away with it.
package preflight

import (
	"sort"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
)

// The four verdicts, worst first. Same vocabulary as the web repository, so a
// finding means the same thing in both products.
const (
	EarnsNothing  = "will_earn_nothing"
	Reduced       = "reduced_earnings"
	CheckYourself = "check_these"
	LooksFine     = "looks_fine"
)

var severity = map[string]int{EarnsNothing: 3, Reduced: 2, CheckYourself: 1, LooksFine: 0}

// Finding is one thing worth knowing before the deploy, in the words the user
// reads.
type Finding struct {
	Verdict string `json:"verdict"`
	Message string `json:"message"`
}

// Device is one other machine in the fleet, reduced to what a preflight needs:
// what to call it, and what it already runs.
type Device struct {
	Name     string   `json:"name"`
	Services []string `json:"services"`
}

// Input is everything the assessment reads. Every field is optional: with an empty
// Input the assessment degrades to what the catalog entry alone says and keeps
// listing what it could not check.
type Input struct {
	// Service is the catalog entry about to be deployed.
	Service catalog.Service
	// Fleet is the OTHER machines registered with this Desktop. The local machine is
	// not in here: Desktop runs one container per service, so its own deployments are
	// a redeploy rather than a second device.
	Fleet []Device
	// DaemonArch is what the container runtime reports about the CPU it runs on
	// ("arm64", "x86_64"). Empty means it could not be read, which is reported as
	// unchecked rather than guessed — the Desktop binary's own architecture is not
	// the same fact when the runtime is a VM or a remote context.
	DaemonArch string
	// RuntimeGap says, in plain words, why this computer cannot run the service at
	// all right now: it needs Docker and no Docker-compatible engine answers. Empty
	// when it can run. Unlike every finding, this is not a judgement about earning:
	// the deploy itself is refused until it is fixed, so the report says that.
	RuntimeGap string
	// Line is this computer's public address as IP checks scored it from the
	// local lists (internal/ipquality), or nil when there is no score: no address
	// known yet, checks off, or nothing on it in the lists.
	Line *ipscore.Score
}

// Report is the whole answer, ready to render. Blocking is false unless the
// service cannot run here at all (Input.RuntimeGap): the findings inform a
// decision, they never take it.
type Report struct {
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	Verdict    string    `json:"verdict"`
	Summary    string    `json:"summary"`
	Findings   []Finding `json:"findings"`
	NotChecked []string  `json:"notChecked"`
	// MachineArch is the architecture the assessment used, empty when unknown.
	MachineArch string `json:"machineArch"`
	Blocking    bool   `json:"blocking"`
}

// Assess answers "what will this realistically do for me?" before the deploy runs.
func Assess(in Input) Report {
	svc := in.Service
	reqs := svc.Requirements
	name := serviceName(svc)
	findings := make([]Finding, 0, 6)

	// The provider forbids the very thing CashPilot does. This outranks every other
	// finding: the outcome is not "earns less", it is a terminated account with the
	// pending balance cancelled, and CashPilot deploying it as a container IS the
	// violation. Saying nothing here would be the worst possible silence, because
	// the tool causes the breach on the user's behalf.
	if reqs.ContainerProhibited {
		findings = append(findings, Finding{
			Verdict: EarnsNothing,
			Message: i18n.T("go.preflight.prohibited"),
		})
	}

	// Hardware the container cannot conjure.
	if reqs.GPU && svc.Docker.GPU != nil {
		// CashPilot passes the GPU in (internal/runtime/gpu.go) and refuses the deploy
		// when it can see this computer has none of that vendor.
		findings = append(findings, Finding{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.gpuPassed"),
		})
	} else if reqs.GPU {
		findings = append(findings, Finding{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.gpu"),
		})
	}

	if storage := strings.TrimSpace(reqs.MinStorage); storage != "" {
		findings = append(findings, Finding{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.storage", "storage", storage),
		})
	}

	// Connection type. Without a score for this computer's line Desktop cannot see
	// whether it sits on a home line or in a datacentre, so this stays an explicitly
	// unverified precondition rather than being dressed up as a check. With one, the
	// finding says what the local lists say, and how sure that is. Either way
	// requirements.hosting_note, which the web app shows only on a worker that
	// reports a hosting connection, is never a finding here.
	lineSettled := lineSettlesConnection(in.Line)
	if reqs.ResidentialIP && !reqs.VPSIP {
		findings = append(findings, residentialFinding(in.Line))
	}

	if bandwidth := strings.TrimSpace(reqs.MinBandwidth); bandwidth != "" {
		findings = append(findings, Finding{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.bandwidth", "bandwidth", bandwidth),
		})
	}

	// A note the catalog author left specifically for this situation.
	if note := strings.TrimSpace(reqs.Note); note != "" {
		findings = append(findings, Finding{Verdict: CheckYourself, Message: note})
	}

	// Does the provider publish a build for this CPU at all? A wrong answer here is
	// not "earns less" but "never starts", so it gets the top verdict. Emulation
	// (Docker Desktop with Rosetta, binfmt/qemu) makes a foreign image run anyway and
	// cannot be detected from here, so that exception is stated rather than guessed.
	archChecked := false
	if strings.TrimSpace(svc.Docker.Image) != "" {
		supported, known := supports(svc.Docker, in.DaemonArch)
		archChecked = known
		switch {
		case known && !supported:
			findings = append(findings, Finding{
				Verdict: EarnsNothing,
				Message: i18n.T("go.preflight.arch.noBuild", "family", Label(Family(in.DaemonArch)), "arch", strings.TrimSpace(in.DaemonArch), "name", name, "builds", describeBuilds(svc.Docker)),
			})
		// The provider does publish a build for this CPU, but as a separate image that
		// Desktop's deploy does not reach for. Reporting the build as a pass would be a
		// promise about an image the user will never get.
		case known && overrideImage(svc.Docker, in.DaemonArch) != "":
			findings = append(findings, Finding{
				Verdict: EarnsNothing,
				Message: i18n.T("go.preflight.arch.separateImage", "family", Label(Family(in.DaemonArch)), "arch", strings.TrimSpace(in.DaemonArch), "name", name),
			})
		}
	}

	peers, peerCount := peersRunning(in.Fleet, svc.Slug)
	fleet, sharedLineLoss := fleetFindings(svc, peers, peerCount)
	findings = append(findings, fleet...)

	// Worst verdict first, keeping the order above within one verdict. The decisive
	// sentence has to be the first one read.
	sort.SliceStable(findings, func(i, j int) bool {
		return severity[findings[i].Verdict] > severity[findings[j].Verdict]
	})

	verdict := LooksFine
	for _, finding := range findings {
		if severity[finding.Verdict] > severity[verdict] {
			verdict = finding.Verdict
		}
	}

	// Say what was NOT checked, so a clean result is not mistaken for a guarantee
	// about things nobody looked at.
	notChecked := []string{
		i18n.T("go.preflight.notChecked.speed"),
		i18n.T("go.preflight.notChecked.disk"),
	}
	if !lineSettled {
		notChecked = append([]string{i18n.T("go.preflight.notChecked.connection")}, notChecked...)
	}
	if strings.TrimSpace(svc.Docker.Image) != "" && !archChecked {
		// No architecture reported, an unusual CPU, or an entry that declares no
		// platforms. Say so instead of implying a pass.
		notChecked = append(notChecked, i18n.T("go.preflight.notChecked.arch"))
	}
	if len(peers) > 0 {
		notChecked = append(notChecked, i18n.T("go.preflight.notChecked.sharedLine"))
	}

	report := Report{
		Slug:        svc.Slug,
		Name:        name,
		Verdict:     verdict,
		Summary:     summary(verdict, svc, sharedLineLoss),
		Findings:    findings,
		NotChecked:  notChecked,
		MachineArch: strings.TrimSpace(in.DaemonArch),
		Blocking:    false, // informed consent, never a block
	}
	// No engine to run it on: "should work normally here" or "you can deploy it
	// anyway" would be false, so the gap is the summary and the report blocks.
	if gap := strings.TrimSpace(in.RuntimeGap); gap != "" {
		report.Verdict = EarnsNothing
		report.Summary = gap
		report.Blocking = true
	}
	return report
}

// lineSettlesConnection is true when IP checks settled what kind of line this
// is: a poor verdict (a list hit) or a good one (a confirmed home line), with a
// known network type. A fair line, a home ASN or a hosting-like name with no
// list hit, is still the user's to check, so the connection stays in the
// unchecked list. So does a poor line of unknown type (an abuse-list or VPN hit
// with no network row): it still warns, but the kind of line is not known.
func lineSettlesConnection(line *ipscore.Score) bool {
	if !line.Scored() || line.IPType == "" || line.IPType == ipscore.TypeUnknown {
		return false
	}
	return line.Verdict == ipscore.Poor || line.Verdict == ipscore.Good
}

// residentialFinding is the home-line requirement, said with what IP checks found
// about this computer's line when they scored it. A poor line is a likely loss;
// a fair or good one stays something to check, because the lists cannot confirm
// a home line.
func residentialFinding(line *ipscore.Score) Finding {
	if !line.Scored() {
		return Finding{Verdict: CheckYourself, Message: i18n.T("go.preflight.residential")}
	}
	reasons := make([]string, 0, len(line.Reasons))
	for _, r := range line.Reasons {
		if text := ReasonText(r); text != "" {
			reasons = append(reasons, text)
		}
	}
	args := []any{"ip", line.IP, "reasons", strings.Join(reasons, "; ")}
	switch line.Verdict {
	case ipscore.Poor:
		return Finding{Verdict: Reduced, Message: i18n.T("go.preflight.residentialPoor", args...)}
	case ipscore.Good:
		return Finding{Verdict: CheckYourself, Message: i18n.T("go.preflight.residentialGood", args...)}
	default:
		return Finding{Verdict: CheckYourself, Message: i18n.T("go.preflight.residentialFair", args...)}
	}
}

// ReasonText is one IP checks reason in the user's words, "" for a code this
// build does not know. The frontend draws the same keys (render/ipquality.ts).
func ReasonText(code string) string {
	switch code {
	case "tor_exit":
		return i18n.T("ipq.reason.torExit")
	case "vpn":
		return i18n.T("ipq.reason.vpn")
	case "hosting_list":
		return i18n.T("ipq.reason.hostingList")
	case "worker_says_hosting":
		return i18n.T("ipq.reason.saysHosting")
	case "worker_says_residential":
		return i18n.T("ipq.reason.saysResidential")
	case "hosting_guess":
		return i18n.T("ipq.reason.hostingGuess")
	case "residential_asn":
		return i18n.T("ipq.reason.residentialAsn")
	case "drop_listed":
		return i18n.T("ipq.reason.dropListed")
	case "ipsum_listed":
		return i18n.T("ipq.reason.ipsumListed")
	case "no_data":
		return i18n.T("ipq.reason.noData")
	}
	return ""
}

// fleetFindings is what the REST of the fleet implies about deploying this here.
//
// Providers cap per internet connection, not per device: a second machine behind
// the same router is two machines to CashPilot and one customer to the provider.
// Desktop cannot see whether those machines share a connection, so every finding
// here is conditional on that and carries the "check this" verdict. A warning
// nobody can act on, fired at users who are fine, is how a safety feature gets
// ignored.
// The second return value is true when the finding describes a LOSS rather than a
// question: the deploy earns nothing if the machines turn out to share one
// connection. The summary needs that, because "should work, as long as the points
// below are true" contradicts a point that says the opposite.
func fleetFindings(svc catalog.Service, peers []string, peerCount int) ([]Finding, bool) {
	if len(peers) == 0 {
		return nil, false
	}
	name := serviceName(svc)
	where := strings.Join(peers, ", ")
	limit := svc.Requirements.DevicesPerIP

	switch {
	// Absent means nobody documented a limit, which is not the same as no limit. The
	// pointer keeps them apart, and collapsing them is how a warning becomes wrong.
	case limit == nil:
		return []Finding{{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.fleet.undocumented", "name", name, "machines", where),
		}}, false
	case *limit == 1:
		return []Finding{{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.fleet.onePerIP", "name", name, "machines", where),
		}}, true
	case *limit == 0:
		return []Finding{{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.fleet.noLimit", "name", name, "machines", where),
		}}, false
	default:
		// Count the MACHINES, not the names shown in the sentence. Two machines can
		// answer to one name (the default is the hostname), and merging them here would
		// under-warn in exactly the case this check exists for.
		instances := peerCount + 1
		if instances <= *limit {
			return nil, false
		}
		return []Finding{{
			Verdict: CheckYourself,
			Message: i18n.T("go.preflight.fleet.overLimit", "name", name, "machines", where, "limit", *limit, "n", instances),
		}}, true
	}
}

// peersRunning names the other machines already running this service, sorted and
// without duplicates so the message reads the same on every render, and separately
// counts how many machines that is.
//
// The two numbers differ, and both are needed. Names are deduplicated for DISPLAY:
// a device name defaults to the hostname, and two Raspberry Pis called "raspberrypi"
// in one house are ordinary, so naming it twice reads as a bug. The COUNT must not
// be deduplicated: those are two real machines, and merging them would under-warn.
func peersRunning(fleet []Device, slug string) (names []string, count int) {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, 0
	}
	seen := map[string]bool{}
	names = make([]string, 0, len(fleet))
	for _, device := range fleet {
		for _, running := range device.Services {
			if strings.TrimSpace(running) != slug {
				continue
			}
			count++
			label := strings.TrimSpace(device.Name)
			if label == "" {
				label = i18n.T("go.preflight.unnamedMachine")
			}
			if !seen[label] {
				seen[label] = true
				names = append(names, label)
			}
			break
		}
	}
	sort.Strings(names)
	return names, count
}

// sharedLineLoss is true when a finding says this deploy earns nothing if the other
// machines share this connection. It changes the summary, because a summary reading
// "should work" over a point that describes a loss is the wrong sentence to stop at.
func summary(verdict string, svc catalog.Service, sharedLineLoss bool) string {
	name := serviceName(svc)
	if svc.Requirements.ContainerProhibited {
		// "will earn nothing" is the right severity but the wrong words: the outcome
		// here is a closed account and a cancelled balance, not a disappointing month.
		return i18n.T("go.preflight.summary.prohibited", "name", name)
	}
	switch verdict {
	case EarnsNothing:
		return i18n.T("go.preflight.summary.nothing", "name", name)
	case Reduced:
		return i18n.T("go.preflight.summary.reduced", "name", name)
	case CheckYourself:
		if sharedLineLoss {
			return i18n.T("go.preflight.summary.sharedLine", "name", name)
		}
		return i18n.T("go.preflight.summary.check", "name", name)
	}
	return i18n.T("go.preflight.summary.fine", "name", name)
}

func serviceName(svc catalog.Service) string {
	if name := strings.TrimSpace(svc.Name); name != "" {
		return name
	}
	if slug := strings.TrimSpace(svc.Slug); slug != "" {
		return slug
	}
	return i18n.T("go.preflight.thisService")
}
