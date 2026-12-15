package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"reflect"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// TestStreamPullProgressHandlesLongLine pins the bufio.Scanner buffer raise: a
// single progress line larger than Scanner's default 64 KiB token size must not
// stop the scan early with bufio.ErrTooLong (which would fail/truncate the pull).
func TestStreamPullProgressHandlesLongLine(t *testing.T) {
	longStatus := strings.Repeat("x", 200*1024) // 200 KiB, well over the 64 KiB default
	stream := `{"status":"` + longStatus + `","id":"layer1"}` + "\n" +
		`{"status":"Pull complete","id":"layer2"}` + "\n"

	var count int
	var last string
	err := streamPullProgress(strings.NewReader(stream), func(s string) {
		count++
		last = s
	})
	if err != nil {
		t.Fatalf("streamPullProgress returned error on a >64 KiB line: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 progress callbacks (a long line must not stop the scan), got %d", count)
	}
	if last != "layer2: Pull complete" {
		t.Fatalf("final progress = %q, want %q", last, "layer2: Pull complete")
	}
}

func TestInstallGuidesCoverSupportedRuntimeChoices(t *testing.T) {
	guides := InstallGuides()
	if len(guides) == 0 {
		t.Fatal("expected install guides for current platform")
	}
	for _, guide := range guides {
		if !guide.Supports(goruntime.GOOS) {
			t.Fatalf("guide %q does not support current platform %q", guide.ID, goruntime.GOOS)
		}
	}
}

func TestManagedRuntimeRoadmapNamesDeferredProviders(t *testing.T) {
	plan := ManagedRuntimeRoadmap()
	if plan.Summary == "" {
		t.Fatal("expected roadmap summary")
	}
	if len(plan.Providers) < 2 {
		t.Fatalf("expected deferred providers, got %#v", plan.Providers)
	}
}

func TestBuildMountsSeparatesNamedVolumesFromHostPaths(t *testing.T) {
	svcEnv := map[string]string{
		"HOST_DIR": "/Users/example/cashpilot-data",
	}
	mounts := buildMounts([]string{
		"cashpilot-data:/var/lib/app",
		"${HOST_DIR}:/data:ro",
	}, svcEnv)
	if len(mounts) != 2 {
		t.Fatalf("expected 2 mounts, got %d", len(mounts))
	}
	if mounts[0].Type != mount.TypeVolume {
		t.Fatalf("expected named volume, got %s", mounts[0].Type)
	}
	if mounts[1].Type != mount.TypeBind {
		t.Fatalf("expected bind mount, got %s", mounts[1].Type)
	}
	if !mounts[1].ReadOnly {
		t.Fatal("expected read-only bind mount")
	}
}

func TestBuildEnvSubstitutesDefaultsAndOverrides(t *testing.T) {
	env := buildEnv(catalog.Service{Docker: catalog.DockerConfig{Env: []catalog.EnvVar{
		{Key: "DEVICE_ID", Default: "cashpilot-{hostname}"},
		{Key: "DEVICE_NAME", Default: "Device-${DEVICE_ID}"},
	}}}, map[string]string{"DEVICE_ID": "desktop-1"})
	if env["DEVICE_NAME"] != "Device-desktop-1" {
		t.Fatalf("expected substituted default, got %q", env["DEVICE_NAME"])
	}
}

// TestTokenizeCommandPlainFlags covers whitespace splitting of a plain flag list
// (honeygain style): each flag and value becomes its own token and ${VAR}
// placeholders are preserved intact for later per-token substitution.
func TestTokenizeCommandPlainFlags(t *testing.T) {
	got := tokenizeCommand("-tou-accept -email ${HONEYGAIN_EMAIL} -pass ${HONEYGAIN_PASSWORD} -device ${HONEYGAIN_DEVICE_NAME}")
	want := []string{"-tou-accept", "-email", "${HONEYGAIN_EMAIL}", "-pass", "${HONEYGAIN_PASSWORD}", "-device", "${HONEYGAIN_DEVICE_NAME}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokenizeCommand = %#v, want %#v", got, want)
	}
}

// TestTokenizeCommandEqualsJoinedFlags covers the -flag=${VAR} form (packetshare,
// storj, mysterium): it must stay a single token so substitution keeps "-flag=" glued
// to the value.
func TestTokenizeCommandEqualsJoinedFlags(t *testing.T) {
	got := tokenizeCommand("-accept-tos -email=${PACKETSHARE_EMAIL} -password=${PACKETSHARE_PASSWORD}")
	want := []string{"-accept-tos", "-email=${PACKETSHARE_EMAIL}", "-password=${PACKETSHARE_PASSWORD}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokenizeCommand = %#v, want %#v", got, want)
	}
}

// TestTokenizeCommandQuotedValuesWithSpaces covers quoting: single- and double-quoted
// groups become one token with the quotes stripped, so a value containing spaces
// (e.g. a device name "My Laptop") is not word-split into two args.
func TestTokenizeCommandQuotedValuesWithSpaces(t *testing.T) {
	got := tokenizeCommand(`-device "My Laptop" -name 'Home Server' -x=${TOKEN}`)
	want := []string{"-device", "My Laptop", "-name", "Home Server", "-x=${TOKEN}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokenizeCommand = %#v, want %#v", got, want)
	}
}

// TestTokenizeCommandCollapsesSurroundingWhitespace covers leading/trailing and
// repeated whitespace (spaces and tabs) collapsing to token boundaries only.
func TestTokenizeCommandCollapsesSurroundingWhitespace(t *testing.T) {
	got := tokenizeCommand("  start   accept \t --token   ${T}  ")
	want := []string{"start", "accept", "--token", "${T}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokenizeCommand = %#v, want %#v", got, want)
	}
	if empty := tokenizeCommand("   \t "); len(empty) != 0 {
		t.Fatalf("tokenizeCommand(whitespace only) = %#v, want empty", empty)
	}
}

// TestBuildCommandArgsCredentialWithShellMetacharsIsSingleArg is the core injection
// regression for security fix S3 (CWE-78). A credential whose value contains shell
// metacharacters (;, $(...), backticks, |, &, quotes) or a space must land in the
// argv as exactly ONE element: the template is tokenized BEFORE substitution and the
// argv is exec'd directly (no `sh -c`), so the metacharacters are inert data, never
// split or expanded.
func TestBuildCommandArgsCredentialWithShellMetacharsIsSingleArg(t *testing.T) {
	cases := []struct {
		name string
		pass string
	}{
		{"semicolon rm", "p; rm -rf /"},
		{"command substitution", "$(touch /pwned)"},
		{"backticks", "`id`"},
		{"embedded space", "hunter 2"},
		{"pipe and ampersand", "a | b & c"},
		{"embedded quotes", `a'b"c`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Generic placeholder names (not a real service's PASSWORD env, no email)
			// keep the secret scanner from flagging these fake fixtures; the code path
			// exercised is identical to a "-pass ${VAR}" service command.
			env := map[string]string{
				"ACCOUNT": "user-a",
				"CRED":    tc.pass,
				"DEVICE":  "device-1",
			}
			args := buildCommandArgs("-tou-accept -email ${ACCOUNT} -pass ${CRED} -device ${DEVICE}", env)
			want := []string{"-tou-accept", "-email", "user-a", "-pass", tc.pass, "-device", "device-1"}
			if !reflect.DeepEqual(args, want) {
				t.Fatalf("buildCommandArgs = %#v, want %#v (credential must be exactly one argv element, unsplit and unexpanded)", args, want)
			}
			// The credential must appear verbatim exactly once, as the argument to -pass.
			count, idx := 0, -1
			for i, a := range args {
				if a == tc.pass {
					count++
					idx = i
				}
			}
			if count != 1 {
				t.Fatalf("credential appears %d times in argv, want exactly 1: %#v", count, args)
			}
			if idx < 1 || args[idx-1] != "-pass" {
				t.Fatalf("credential is not the single argument to -pass: %#v", args)
			}
		})
	}
}

// TestBuildCommandArgsEqualsJoinedCredentialIsSingleArg proves the -password=${VAR}
// form (packetshare) also collapses to one argv element even when the value carries
// shell metacharacters — "-password=" stays glued to the raw credential.
func TestBuildCommandArgsEqualsJoinedCredentialIsSingleArg(t *testing.T) {
	env := map[string]string{
		"ACCOUNT": "user-a",
		"CRED":    "x; rm -rf / $(reboot)",
	}
	args := buildCommandArgs("-accept-tos -email=${ACCOUNT} -password=${CRED}", env)
	want := []string{"-accept-tos", "-email=user-a", "-password=x; rm -rf / $(reboot)"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("buildCommandArgs = %#v, want %#v", args, want)
	}
}

// TestBuildCommandArgsEmptyTemplateReturnsNil covers the guard: an empty or
// all-whitespace command template produces a nil argv, so Docker Cmd is left unset and
// the image default is kept (matching the old empty-command behaviour).
func TestBuildCommandArgsEmptyTemplateReturnsNil(t *testing.T) {
	if got := buildCommandArgs("", nil); got != nil {
		t.Fatalf("buildCommandArgs(\"\") = %#v, want nil", got)
	}
	if got := buildCommandArgs("   \t ", nil); got != nil {
		t.Fatalf("buildCommandArgs(whitespace) = %#v, want nil", got)
	}
}

// TestCPUPercentTwoSampleDeltaYieldsExpectedPercent pins the arithmetic of the
// two-sample fix with a known answer: cpuDelta = 1e9, systemDelta = 10e9,
// onlineCPUs = 4 -> (1e9 / 10e9) * 4 * 100 = 40%.
func TestCPUPercentTwoSampleDeltaYieldsExpectedPercent(t *testing.T) {
	got := cpuPercent(0, 1_000_000_000, 0, 10_000_000_000, 4)
	if got != 40 {
		t.Fatalf("cpuPercent = %v, want 40", got)
	}
}

// TestCPUPercentGuardsReturnZero verifies every guard clause returns 0 rather than
// a NaN, Inf, or huge underflowed value.
func TestCPUPercentGuardsReturnZero(t *testing.T) {
	cases := []struct {
		name                                     string
		preTotal, curTotal, preSystem, curSystem uint64
		onlineCPUs                               float64
	}{
		{"zero system delta", 0, 1_000_000_000, 5_000_000_000, 5_000_000_000, 4},
		{"zero cpu delta", 500_000_000, 500_000_000, 0, 10_000_000_000, 4},
		{"zero online cpus", 0, 1_000_000_000, 0, 10_000_000_000, 0},
		{"backwards cpu counter", 2_000_000_000, 1_000_000_000, 0, 10_000_000_000, 4},
		{"backwards system counter", 0, 1_000_000_000, 10_000_000_000, 5_000_000_000, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cpuPercent(tc.preTotal, tc.curTotal, tc.preSystem, tc.curSystem, tc.onlineCPUs)
			if got != 0 {
				t.Fatalf("cpuPercent = %v, want 0", got)
			}
		})
	}
}

// TestCPUPercentSingleSampleBugIsWrong locks the intent of the two-sample fix. A
// single one-shot sample has pre counters = 0, so cpuPercent computes a lifetime
// average that does NOT reflect current load. Here a container pegging one core
// over the sample window (delta 1e9 / 1e9 = 100%) has only used 5e9 ns of CPU
// across 500e9 ns of lifetime system time: the buggy single-sample call reports
// 1%, while the correct two-sample delta reports 100%.
func TestCPUPercentSingleSampleBugIsWrong(t *testing.T) {
	const onlineCPUs = 1

	// OLD behaviour: one one-shot sample, pre counters zero -> lifetime average.
	buggy := cpuPercent(0, 5_000_000_000, 0, 500_000_000_000, onlineCPUs)
	if buggy != 1 {
		t.Fatalf("single-sample lifetime average = %v, want 1", buggy)
	}

	// NEW behaviour: two samples one interval apart -> true current load.
	correct := cpuPercent(5_000_000_000, 6_000_000_000, 500_000_000_000, 501_000_000_000, onlineCPUs)
	if correct != 100 {
		t.Fatalf("two-sample current load = %v, want 100", correct)
	}

	if buggy == correct {
		t.Fatal("single-sample and two-sample results must differ; the bug has to be observable")
	}
}

// TestMemoryMBSubtractsInactiveFile checks that reclaimable page cache
// (inactive_file) is excluded, matching `docker stats`.
func TestMemoryMBSubtractsInactiveFile(t *testing.T) {
	const mib = 1024 * 1024
	got := memoryMB(container.MemoryStats{
		Usage: 200 * mib,
		Stats: map[string]uint64{"inactive_file": 50 * mib},
	})
	if got != 150 {
		t.Fatalf("memoryMB = %v, want 150", got)
	}
}

// TestMemoryMBFallsBackToUsage checks the guards: no inactive_file key, or an
// inactive_file larger than Usage, both fall back to raw Usage without underflow.
func TestMemoryMBFallsBackToUsage(t *testing.T) {
	const mib = 1024 * 1024
	if got := memoryMB(container.MemoryStats{Usage: 128 * mib}); got != 128 {
		t.Fatalf("memoryMB without inactive_file = %v, want 128", got)
	}
	if got := memoryMB(container.MemoryStats{
		Usage: 64 * mib,
		Stats: map[string]uint64{"inactive_file": 999 * mib},
	}); got != 64 {
		t.Fatalf("memoryMB with oversized inactive_file = %v, want 64", got)
	}
}

// mib is one mebibyte, used to build memory figures in the stats-math tests.
const mib = 1024 * 1024

// statsJSON marshals a container.StatsResponse with the given counters, mimicking the
// JSON the daemon streams from ContainerStatsOneShot. It drives the sampling code
// without a Docker daemon.
func statsJSON(t *testing.T, total, system uint64, onlineCPUs uint32, memUsage, inactiveFile uint64) string {
	t.Helper()
	var sr container.StatsResponse
	sr.CPUStats.CPUUsage.TotalUsage = total
	sr.CPUStats.SystemUsage = system
	sr.CPUStats.OnlineCPUs = onlineCPUs
	sr.MemoryStats.Usage = memUsage
	if inactiveFile > 0 {
		sr.MemoryStats.Stats = map[string]uint64{"inactive_file": inactiveFile}
	}
	b, err := json.Marshal(sr)
	if err != nil {
		t.Fatalf("marshal stats: %v", err)
	}
	return string(b)
}

// fakeStat is one canned ContainerStatsOneShot result: either a JSON body or an error.
type fakeStat struct {
	body string
	err  error
}

// fakeStatsClient implements statsClient, returning canned results in sequence (the
// last entry repeats once the sequence is exhausted, e.g. for the concurrent calls
// statsForContainers makes). It is safe for concurrent use so -race can vet the fan-out.
type fakeStatsClient struct {
	mu    sync.Mutex
	seq   []fakeStat
	calls int
}

func (f *fakeStatsClient) ContainerStats(_ context.Context, _ string, _ client.ContainerStatsOptions) (client.ContainerStatsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s fakeStat
	switch {
	case f.calls < len(f.seq):
		s = f.seq[f.calls]
	case len(f.seq) > 0:
		s = f.seq[len(f.seq)-1]
	}
	f.calls++
	if s.err != nil {
		return client.ContainerStatsResult{}, s.err
	}
	return client.ContainerStatsResult{Body: io.NopCloser(strings.NewReader(s.body))}, nil
}

// TestSampleFromResponseExtractsCountersAndMemory covers the pure field extraction,
// including the inactive_file memory adjustment, with no Docker daemon.
func TestSampleFromResponseExtractsCountersAndMemory(t *testing.T) {
	var sr container.StatsResponse
	sr.CPUStats.CPUUsage.TotalUsage = 6_000_000_000
	sr.CPUStats.SystemUsage = 500_000_000_000
	sr.CPUStats.OnlineCPUs = 8
	sr.MemoryStats.Usage = 200 * mib
	sr.MemoryStats.Stats = map[string]uint64{"inactive_file": 50 * mib}

	got := sampleFromResponse(sr)
	if got.cpuTotal != 6_000_000_000 || got.systemCPU != 500_000_000_000 {
		t.Fatalf("cpu counters = %d/%d, want 6e9/5e11", got.cpuTotal, got.systemCPU)
	}
	if got.onlineCPUs != 8 {
		t.Fatalf("onlineCPUs = %v, want 8", got.onlineCPUs)
	}
	if got.memoryMB != 150 { // 200 MiB Usage minus 50 MiB inactive_file
		t.Fatalf("memoryMB = %v, want 150", got.memoryMB)
	}
}

// TestSampleFromResponseFallsBackToPercpuUsage covers the OnlineCPUs==0 fallback path.
func TestSampleFromResponseFallsBackToPercpuUsage(t *testing.T) {
	var sr container.StatsResponse
	sr.CPUStats.OnlineCPUs = 0 // daemon did not report it
	sr.CPUStats.CPUUsage.PercpuUsage = []uint64{10, 20, 30, 40}
	if got := sampleFromResponse(sr); got.onlineCPUs != 4 {
		t.Fatalf("onlineCPUs fallback = %v, want 4 (len PercpuUsage)", got.onlineCPUs)
	}
}

// TestCombineSamplesKnownAnswer pins the two-sample combination: cpuDelta = 1e9,
// systemDelta = 10e9, onlineCPUs = 4 -> 40%, with memory taken from the later sample.
func TestCombineSamplesKnownAnswer(t *testing.T) {
	a := containerSample{cpuTotal: 5_000_000_000, systemCPU: 500_000_000_000, onlineCPUs: 4, memoryMB: 10}
	b := containerSample{cpuTotal: 6_000_000_000, systemCPU: 510_000_000_000, onlineCPUs: 4, memoryMB: 42}
	cpu, mem := combineSamples(a, b)
	if cpu != 40 {
		t.Fatalf("combineSamples cpu = %v, want 40", cpu)
	}
	if mem != 42 { // memory taken from the later sample b
		t.Fatalf("combineSamples mem = %v, want 42 (sample b)", mem)
	}
}

// TestCombineSamplesGuardsAndMemoryFromB covers the guard paths (zero and backwards
// deltas), and that memory always comes from the later sample b.
func TestCombineSamplesGuardsAndMemoryFromB(t *testing.T) {
	a := containerSample{cpuTotal: 5_000_000_000, systemCPU: 100_000_000_000, onlineCPUs: 4, memoryMB: 1}
	b := containerSample{cpuTotal: 5_000_000_000, systemCPU: 110_000_000_000, onlineCPUs: 4, memoryMB: 7}
	if cpu, mem := combineSamples(a, b); cpu != 0 || mem != 7 {
		t.Fatalf("zero cpu delta: cpu=%v mem=%v, want 0 and 7", cpu, mem)
	}
	a2 := containerSample{cpuTotal: 1_000_000_000, systemCPU: 200_000_000_000, onlineCPUs: 4, memoryMB: 3}
	b2 := containerSample{cpuTotal: 2_000_000_000, systemCPU: 100_000_000_000, onlineCPUs: 4, memoryMB: 9}
	if cpu, _ := combineSamples(a2, b2); cpu != 0 {
		t.Fatalf("backwards system counter: cpu=%v, want 0", cpu)
	}
}

// TestSampleStatsDecodesCannedResponse covers the read+decode path via a fake client.
func TestSampleStatsDecodesCannedResponse(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{{body: statsJSON(t, 6_000_000_000, 500_000_000_000, 8, 200*mib, 50*mib)}}}
	got, ok := sampleStats(context.Background(), f, "id")
	if !ok {
		t.Fatal("sampleStats ok = false, want true")
	}
	if got.cpuTotal != 6_000_000_000 || got.onlineCPUs != 8 || got.memoryMB != 150 {
		t.Fatalf("sampleStats decoded %+v, want cpuTotal 6e9 / onlineCPUs 8 / mem 150", got)
	}
}

// TestSampleStatsReaderErrorReturnsNotOK covers the ContainerStatsOneShot error path.
func TestSampleStatsReaderErrorReturnsNotOK(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{{err: errors.New("stats unavailable")}}}
	if _, ok := sampleStats(context.Background(), f, "id"); ok {
		t.Fatal("sampleStats ok = true on reader error, want false")
	}
}

// TestSampleStatsDecodeErrorReturnsNotOK covers the JSON-decode error path.
func TestSampleStatsDecodeErrorReturnsNotOK(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{{body: "this is not json"}}}
	if _, ok := sampleStats(context.Background(), f, "id"); ok {
		t.Fatal("sampleStats ok = true on decode error, want false")
	}
}

// TestStatsReturnsZeroWhenNotRunning covers the early return; cli is never touched.
func TestStatsReturnsZeroWhenNotRunning(t *testing.T) {
	p := &DockerProvider{}
	if cpu, mem := p.stats(context.Background(), nil, "id", false); cpu != 0 || mem != 0 {
		t.Fatalf("stats(running=false) = %v,%v want 0,0", cpu, mem)
	}
}

// TestStatsTwoSampleComputesLiveCPU covers the full two-sample orchestration (read A,
// wait, read B, combine) via a fake client, with no Docker daemon.
func TestStatsTwoSampleComputesLiveCPU(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{
		{body: statsJSON(t, 5_000_000_000, 500_000_000_000, 4, 100*mib, 0)},
		{body: statsJSON(t, 6_000_000_000, 510_000_000_000, 4, 128*mib, 0)},
	}}
	p := &DockerProvider{}
	cpu, mem := p.stats(context.Background(), f, "id", true)
	if cpu != 40 {
		t.Fatalf("stats cpu = %v, want 40", cpu)
	}
	if mem != 128 {
		t.Fatalf("stats mem = %v, want 128 (sample b)", mem)
	}
}

// TestStatsFirstSampleFailureReturnsZero covers the sample-A failure branch.
func TestStatsFirstSampleFailureReturnsZero(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{{err: errors.New("boom")}}}
	p := &DockerProvider{}
	if cpu, mem := p.stats(context.Background(), f, "id", true); cpu != 0 || mem != 0 {
		t.Fatalf("first-sample failure = %v,%v want 0,0", cpu, mem)
	}
}

// TestStatsCtxCancelledDuringWaitReturnsSampleAMemory covers the ctx.Done() branch of
// the wait: CPU is 0 but sample A's memory is still returned.
func TestStatsCtxCancelledDuringWaitReturnsSampleAMemory(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{{body: statsJSON(t, 5_000_000_000, 500_000_000_000, 4, 64*mib, 0)}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: the wait select takes the ctx.Done() branch at once
	p := &DockerProvider{}
	cpu, mem := p.stats(ctx, f, "id", true)
	if cpu != 0 {
		t.Fatalf("ctx-cancelled cpu = %v, want 0", cpu)
	}
	if mem != 64 {
		t.Fatalf("ctx-cancelled mem = %v, want 64 (sample A memory)", mem)
	}
}

// TestStatsSecondSampleFailureReturnsSampleAMemory covers the sample-B failure branch
// after a successful sample A.
func TestStatsSecondSampleFailureReturnsSampleAMemory(t *testing.T) {
	f := &fakeStatsClient{seq: []fakeStat{
		{body: statsJSON(t, 5_000_000_000, 500_000_000_000, 4, 96*mib, 0)},
		{err: errors.New("container gone")},
	}}
	p := &DockerProvider{}
	cpu, mem := p.stats(context.Background(), f, "id", true)
	if cpu != 0 {
		t.Fatalf("second-sample failure cpu = %v, want 0", cpu)
	}
	if mem != 96 {
		t.Fatalf("second-sample failure mem = %v, want 96 (sample A memory)", mem)
	}
}

// TestStatsForContainersMapsFieldsAndSamplesConcurrently covers the concurrent fan-out
// and the ContainerInfo mapping (via toContainerInfo) with a fake client and -race.
func TestStatsForContainersMapsFieldsAndSamplesConcurrently(t *testing.T) {
	// One body, repeated for every (concurrent) call: A==B, so running containers
	// report CPU 0 with the sample's memory; exited containers are not sampled.
	f := &fakeStatsClient{seq: []fakeStat{{body: statsJSON(t, 5_000_000_000, 500_000_000_000, 4, 64*mib, 0)}}}
	containers := []container.Summary{
		{ID: "id-a", Names: []string{"/cashpilot-alpha"}, Image: "img-a", State: "running", Labels: map[string]string{LabelService: "alpha"}},
		{ID: "id-b", Names: []string{"/cashpilot-beta"}, Image: "img-b", State: "running", Labels: map[string]string{LabelService: "beta"}},
		{ID: "id-c", Names: []string{"/cashpilot-gamma"}, Image: "img-c", State: "exited", Labels: map[string]string{LabelService: "gamma"}},
		{ID: "id-d", Names: nil, Image: "img-d", State: "exited", Labels: map[string]string{LabelService: "delta"}},
	}
	p := &DockerProvider{}
	out := p.statsForContainers(context.Background(), f, containers)
	if len(out) != 4 {
		t.Fatalf("len(out) = %d, want 4", len(out))
	}
	if out[0].Slug != "alpha" || out[0].ContainerID != "id-a" || out[0].Name != "cashpilot-alpha" || out[0].Image != "img-a" || out[0].Status != "running" {
		t.Fatalf("out[0] mapping wrong: %+v", out[0])
	}
	if out[0].MemoryMB != 64 { // running -> sampled
		t.Fatalf("out[0] memory = %v, want 64", out[0].MemoryMB)
	}
	if out[2].Slug != "gamma" || out[2].Name != "cashpilot-gamma" || out[2].Status != "exited" {
		t.Fatalf("out[2] mapping wrong: %+v", out[2])
	}
	if out[2].CPUPercent != 0 || out[2].MemoryMB != 0 { // exited -> not sampled
		t.Fatalf("exited container out[2] = cpu %v mem %v, want 0/0", out[2].CPUPercent, out[2].MemoryMB)
	}
	if out[3].Name != "" { // empty Names -> empty display name
		t.Fatalf("out[3] name = %q, want empty", out[3].Name)
	}
}

// TestDockerClientHostSeam pins dockerClient's optional-host seam: with no host it
// builds the env/default client exactly as before, and an explicit host is applied
// to the resulting client (no daemon connection is made). This is the seam a future
// bundled-runtime provider uses to target a specific socket instead of the ambient
// Docker context.
func TestDockerClientHostSeam(t *testing.T) {
	def, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient() error: %v", err)
	}
	def.Close()

	const host = "tcp://127.0.0.1:2375"
	cli, err := dockerClient(host)
	if err != nil {
		t.Fatalf("dockerClient(host) error: %v", err)
	}
	defer cli.Close()
	if cli.DaemonHost() != host {
		t.Fatalf("expected host override %q, got %q", host, cli.DaemonHost())
	}
}

// dialTestDocker returns a Docker client pointed at a live daemon, or skips the
// test. It first tries dockerClient() (the same env/default-socket path the app
// uses) and, if that cannot be pinged, falls back to the endpoint the docker CLI's
// current context resolves to — e.g. Colima, when /var/run/docker.sock is not
// wired to the running daemon. The caller owns the returned client.
func dialTestDocker(t *testing.T) *client.Client {
	t.Helper()
	if cli, err := dockerClient(); err == nil {
		if _, perr := cli.Ping(context.Background(), client.PingOptions{NegotiateAPIVersion: true}); perr == nil {
			return cli
		}
		cli.Close()
	}
	out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		t.Skipf("docker not available (context inspect failed): %v", err)
	}
	host := strings.TrimSpace(string(out))
	if host == "" {
		t.Skip("docker not available (empty context endpoint)")
	}
	cli, err := client.NewClientWithOpts(client.WithHost(host))
	if err != nil {
		t.Skipf("docker not available (client init failed): %v", err)
	}
	if _, err := cli.Ping(context.Background(), client.PingOptions{NegotiateAPIVersion: true}); err != nil {
		cli.Close()
		t.Skipf("docker daemon not reachable at %s: %v", host, err)
	}
	return cli
}

// TestDockerStatsIntegrationReportsLiveCPU exercises the real two-sample stats()
// against a throwaway busy-loop container. It runs only when a Docker daemon is
// reachable and not in -short mode, so CI without Docker stays green. It never
// touches any pre-existing container (e.g. unrelated k3d-* containers on this
// host): it creates, samples, and force-removes only its own uniquely-named
// throwaway.
func TestDockerStatsIntegrationReportsLiveCPU(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping docker integration test in -short mode")
	}
	cli := dialTestDocker(t)
	defer cli.Close()

	ctx := context.Background()

	const img = "busybox:1.37.0" // pinned tag, never :latest
	if err := pullImage(ctx, cli, img, nil); err != nil {
		t.Skipf("could not pull %s: %v", img, err)
	}

	name := fmt.Sprintf("cashpilot-cputest-%d", time.Now().UnixNano())
	created, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{
			Image: img,
			Cmd:   []string{"sh", "-c", "while true; do :; done"},
		},
		HostConfig: &container.HostConfig{},
		Name:       name,
	})
	if err != nil {
		t.Fatalf("create throwaway container %s: %v", name, err)
	}
	// ALWAYS clean up our own container, even on failure. Use a fresh context so
	// removal still runs if ctx has been cancelled.
	defer func() {
		_, _ = cli.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true})
	}()

	if _, err := cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatalf("start throwaway container %s: %v", name, err)
	}

	// Let the busy loop spin up before the two samples are taken.
	time.Sleep(500 * time.Millisecond)

	// Read onlineCPUs directly to bound the assertion's ceiling.
	sample, ok := sampleStats(ctx, cli, created.ID)
	if !ok {
		t.Fatal("could not read a container stats sample")
	}
	onlineCPUs := sample.onlineCPUs
	if onlineCPUs <= 0 {
		onlineCPUs = float64(goruntime.NumCPU())
	}

	p := &DockerProvider{}
	cpu, mem := p.stats(ctx, cli, created.ID, true)
	t.Logf("live docker stats: CPU%%=%.2f memory=%.2f MB onlineCPUs=%.0f container=%s", cpu, mem, onlineCPUs, name)

	if math.IsNaN(cpu) || math.IsInf(cpu, 0) {
		t.Fatalf("CPU%% is not finite: %v", cpu)
	}
	if cpu <= 0 {
		t.Fatalf("expected CPU%% > 0 for a busy-loop container, got %v", cpu)
	}
	ceiling := onlineCPUs*100 + 50 // slack for scheduling/measurement noise
	if cpu > ceiling {
		t.Fatalf("CPU%% %v exceeds ceiling %v (onlineCPUs=%.0f)", cpu, ceiling, onlineCPUs)
	}
	if mem <= 0 {
		t.Fatalf("expected memory > 0 MB for a running container, got %v", mem)
	}
}

// oomPtr returns a pointer to i for building catalog.ResourceLimits.OomScoreAdj
// (a *int, so an absent value is distinguishable from an explicit 0) in tests.
func oomPtr(i int) *int { return &i }

// TestParseMemoryBytes pins the Docker-style binary-unit parsing used for the
// docker.resources mem_limit/mem_reservation strings: k/m/g/t are 1024-based (so
// "768m" is 768 MiB, not 768 MB), an optional trailing "b", surrounding
// whitespace, mixed case and a fractional mantissa are accepted, and
// empty/non-positive/garbage/overflowing values are rejected so a bad service
// definition fails fast instead of deploying an earner unbounded.
//
// This is the single canonical parser for both the Docker path (applyResourceLimits,
// which fails fast on error) and the native process path (resource_limits_linux.go /
// resource_limits_windows.go, which treat an error as "skip the cap" and run the
// earner best-effort uncapped) — so this test also covers the size grammar the
// native cgroup/Job-Object callers rely on (formerly a separate parseMemBytes in
// resource_limits.go / resource_limits_test.go, now unified here).
func TestParseMemoryBytes(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{in: "768m", want: 768 * 1024 * 1024},            // mysterium
		{in: "2g", want: 2 * 1024 * 1024 * 1024},         // storj
		{in: "1536m", want: 1536 * 1024 * 1024},          // anyone-protocol
		{in: "256m", want: 256 * 1024 * 1024},            // honeygain/earnapp/proxyrack
		{in: "128m", want: 128 * 1024 * 1024},            // expendable earners
		{in: "512k", want: 512 * 1024},                   // kibibytes
		{in: "1024", want: 1024},                         // bare byte count, no suffix
		{in: "1024b", want: 1024},                        // bare byte count, explicit trailing "b"
		{in: "2gb", want: 2 * 1024 * 1024 * 1024},        // explicit trailing "b"
		{in: "1gb", want: 1024 * 1024 * 1024},            // explicit trailing "b"
		{in: "512mb", want: 512 * 1024 * 1024},           // explicit trailing "b"
		{in: "4kb", want: 4 * 1024},                      // explicit trailing "b"
		{in: "1t", want: 1024 * 1024 * 1024 * 1024},      // tebibytes
		{in: "1tb", want: 1024 * 1024 * 1024 * 1024},     // tebibytes, explicit trailing "b"
		{in: "768M", want: 768 * 1024 * 1024},            // case-insensitive suffix
		{in: " 256m ", want: 256 * 1024 * 1024},          // surrounding whitespace
		{in: "1.5g", want: 1536 * 1024 * 1024},           // fractional mantissa
		{in: "", wantErr: true},                          // empty
		{in: "   ", wantErr: true},                       // whitespace only
		{in: "b", wantErr: true},                         // unit only, no number
		{in: "m", wantErr: true},                         // unit only, no number
		{in: "abc", wantErr: true},                       // not a number
		{in: "12x", wantErr: true},                       // trailing character isn't a known unit
		{in: "g2", wantErr: true},                        // unit-like character isn't trailing
		{in: "0", wantErr: true},                         // non-positive
		{in: "0m", wantErr: true},                        // non-positive
		{in: "0g", wantErr: true},                        // non-positive
		{in: "-5m", wantErr: true},                       // negative
		{in: "100000000000000000000000t", wantErr: true}, // overflows a 64-bit byte count
	}
	for _, tc := range cases {
		got, err := parseMemoryBytes(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parseMemoryBytes(%q) = %d, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseMemoryBytes(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseMemoryBytes(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// TestApplyResourceLimitsSetsHostConfig verifies a protected service's
// docker.resources block lands on the container HostConfig: the hard memory
// ceiling is parsed to bytes, the negative OOM score is applied, and memory-swap
// is deliberately left unset (0) so Docker derives it from Memory instead of
// pinning swap.
func TestApplyResourceLimitsSetsHostConfig(t *testing.T) {
	hc := &container.HostConfig{}
	res := catalog.ResourceLimits{MemLimit: "2g", OomScoreAdj: oomPtr(-100)}
	if err := applyResourceLimits(hc, res); err != nil {
		t.Fatalf("applyResourceLimits returned error: %v", err)
	}
	if want := int64(2 * 1024 * 1024 * 1024); hc.Memory != want {
		t.Fatalf("Memory = %d, want %d", hc.Memory, want)
	}
	if hc.OomScoreAdj != -100 {
		t.Fatalf("OomScoreAdj = %d, want -100", hc.OomScoreAdj)
	}
	if hc.MemorySwap != 0 {
		t.Fatalf("MemorySwap = %d, want 0 (must be left unset)", hc.MemorySwap)
	}
	if hc.MemoryReservation != 0 {
		t.Fatalf("MemoryReservation = %d, want 0 (not specified)", hc.MemoryReservation)
	}
}

// TestApplyResourceLimitsSetsReservation covers the optional soft limit: when
// mem_reservation is present it is parsed and set alongside the hard mem_limit.
func TestApplyResourceLimitsSetsReservation(t *testing.T) {
	hc := &container.HostConfig{}
	res := catalog.ResourceLimits{MemLimit: "768m", MemReservation: "256m", OomScoreAdj: oomPtr(200)}
	if err := applyResourceLimits(hc, res); err != nil {
		t.Fatalf("applyResourceLimits returned error: %v", err)
	}
	if want := int64(768 * 1024 * 1024); hc.Memory != want {
		t.Fatalf("Memory = %d, want %d", hc.Memory, want)
	}
	if want := int64(256 * 1024 * 1024); hc.MemoryReservation != want {
		t.Fatalf("MemoryReservation = %d, want %d", hc.MemoryReservation, want)
	}
	if hc.OomScoreAdj != 200 {
		t.Fatalf("OomScoreAdj = %d, want 200", hc.OomScoreAdj)
	}
}

// TestApplyResourceLimitsAbsentLeavesDefaults verifies an empty docker.resources
// block touches nothing: memory stays unlimited (0) and OomScoreAdj stays at the
// daemon default (0). A nil OomScoreAdj must be left alone rather than written as
// an explicit 0.
func TestApplyResourceLimitsAbsentLeavesDefaults(t *testing.T) {
	hc := &container.HostConfig{}
	if err := applyResourceLimits(hc, catalog.ResourceLimits{}); err != nil {
		t.Fatalf("applyResourceLimits returned error: %v", err)
	}
	if hc.Memory != 0 || hc.MemoryReservation != 0 || hc.MemorySwap != 0 || hc.OomScoreAdj != 0 {
		t.Fatalf("expected all limits unset, got Memory=%d MemoryReservation=%d MemorySwap=%d OomScoreAdj=%d",
			hc.Memory, hc.MemoryReservation, hc.MemorySwap, hc.OomScoreAdj)
	}
}

// TestApplyResourceLimitsRejectsBadValue makes a malformed size fail the deploy
// (rather than silently running the earner unbounded) and leaves HostConfig
// unmodified.
func TestApplyResourceLimitsRejectsBadValue(t *testing.T) {
	for _, res := range []catalog.ResourceLimits{
		{MemLimit: "notasize"},
		{MemReservation: "12x"},
	} {
		hc := &container.HostConfig{}
		if err := applyResourceLimits(hc, res); err == nil {
			t.Errorf("applyResourceLimits(%+v) = nil error, want error", res)
		}
		if hc.Memory != 0 || hc.MemoryReservation != 0 {
			t.Errorf("HostConfig mutated on error: %+v", hc)
		}
	}
}

// TestBuildEnvFiltersUndeclaredAndSubstitutesHostname covers CashPilot-Desktop-ada:
// an orphaned (non-catalog) override key is dropped, and {hostname} is expanded to the
// real host on BOTH defaults and overrides (an unedited form resubmits the raw default).
func TestBuildEnvFiltersUndeclaredAndSubstitutesHostname(t *testing.T) {
	svc := catalog.Service{Docker: catalog.DockerConfig{Env: []catalog.EnvVar{
		{Key: "DEVICE_ID", Default: "cashpilot-{hostname}"},
	}}}
	env := buildEnv(svc, map[string]string{"ORPHAN": "leak", "DEVICE_ID": "cashpilot-{hostname}"})
	if _, ok := env["ORPHAN"]; ok {
		t.Fatalf("undeclared override leaked into env: %q", env["ORPHAN"])
	}
	if strings.Contains(env["DEVICE_ID"], "{hostname}") {
		t.Fatalf("{hostname} left unexpanded in an override: %q", env["DEVICE_ID"])
	}
	if want := "cashpilot-" + DeviceHostname(); env["DEVICE_ID"] != want {
		t.Fatalf("DEVICE_ID = %q, want %q", env["DEVICE_ID"], want)
	}
}

// TestApplyResourceLimitsSetsCPUShares verifies the relative CPU weight lands on
// the HostConfig, and that the zero value (absent from YAML) touches nothing —
// Docker reads 0 as "use the default", so absence needs no pointer.
func TestApplyResourceLimitsSetsCPUShares(t *testing.T) {
	hc := &container.HostConfig{}
	if err := applyResourceLimits(hc, catalog.ResourceLimits{CPUShares: 4096}); err != nil {
		t.Fatalf("applyResourceLimits returned error: %v", err)
	}
	if hc.CPUShares != 4096 {
		t.Fatalf("CPUShares = %d, want 4096", hc.CPUShares)
	}

	hc = &container.HostConfig{}
	if err := applyResourceLimits(hc, catalog.ResourceLimits{MemLimit: "256m"}); err != nil {
		t.Fatalf("applyResourceLimits returned error: %v", err)
	}
	if hc.CPUShares != 0 {
		t.Fatalf("CPUShares = %d, want 0 (absent must stay absent)", hc.CPUShares)
	}
}

// TestApplyResourceLimitsRejectsOutOfRangeCPUShares pins the kernel range
// (2..262144): a value outside it never does what the catalog author meant, and
// failing fast at deploy beats being silently clamped at create time. 1 and 0
// below, 262145 above; 2 and 262144 are the accepted edges.
func TestApplyResourceLimitsRejectsOutOfRangeCPUShares(t *testing.T) {
	for _, bad := range []int64{1, -1, 262145} {
		hc := &container.HostConfig{}
		if err := applyResourceLimits(hc, catalog.ResourceLimits{CPUShares: bad}); err == nil {
			t.Fatalf("cpu_shares=%d was accepted; want an error", bad)
		}
		if hc.CPUShares != 0 {
			t.Fatalf("cpu_shares=%d partially applied: HostConfig.CPUShares = %d", bad, hc.CPUShares)
		}
	}
	for _, edge := range []int64{2, 262144} {
		hc := &container.HostConfig{}
		if err := applyResourceLimits(hc, catalog.ResourceLimits{CPUShares: edge}); err != nil {
			t.Fatalf("cpu_shares=%d rejected: %v", edge, err)
		}
		if hc.CPUShares != edge {
			t.Fatalf("CPUShares = %d, want %d", hc.CPUShares, edge)
		}
	}
}

// TestBuildPortsParsesAndRejects covers buildPorts, which had no test and now has
// an error path: moby's network.Port is a parsed value, where the old nat.Port was
// a raw string that got handed to the daemon and failed at container-create time.
func TestBuildPortsParsesAndRejects(t *testing.T) {
	ports, bindings, err := buildPorts([]string{"4449:4449", "8080:9090/udp"})
	if err != nil {
		t.Fatalf("buildPorts: %v", err)
	}
	if len(ports) != 2 || len(bindings) != 2 {
		t.Fatalf("expected 2 ports and 2 bindings, got %d and %d", len(ports), len(bindings))
	}
	tcp, err := network.ParsePort("4449/tcp")
	if err != nil {
		t.Fatalf("ParsePort: %v", err)
	}
	if _, ok := ports[tcp]; !ok {
		t.Fatalf("4449 did not default to tcp; got %v", ports)
	}
	if got := bindings[tcp]; len(got) != 1 || got[0].HostPort != "4449" {
		t.Fatalf("unexpected host binding for 4449/tcp: %v", got)
	}
	udp, err := network.ParsePort("9090/udp")
	if err != nil {
		t.Fatalf("ParsePort: %v", err)
	}
	if got := bindings[udp]; len(got) != 1 || got[0].HostPort != "8080" {
		t.Fatalf("expected host 8080 bound to 9090/udp, got %v", got)
	}

	// A typo must fail the deploy, not quietly publish nothing. Before, anything
	// without exactly one colon was skipped and the container started portless.
	// "ip:host:container" is the schema's other form (Sia's loopback dashboard), so
	// only a front part that is not an address is a typo.
	for _, bad := range []string{"8080:notaport", "8080", "localhost:8080:9090", "1:2:3:4", ""} {
		if _, _, err := buildPorts([]string{bad}); err == nil {
			t.Fatalf("expected an error for the port mapping %q", bad)
		}
	}
	_, addressed, err := buildPorts([]string{"127.0.0.1:8080:9090"})
	if err != nil {
		t.Fatalf("an addressed port was refused: %v", err)
	}
	tcp9090, _ := network.ParsePort("9090/tcp")
	if got := addressed[tcp9090]; len(got) != 1 || got[0].HostPort != "8080" || got[0].HostIP.String() != "127.0.0.1" {
		t.Fatalf("127.0.0.1:8080:9090 bound to %v, want 127.0.0.1:8080", got)
	}
}

// useAmbientDocker points the env-based client at a reachable daemon, or skips.
// DockerProvider always builds its client from the environment, so when the default
// socket is not wired to the running daemon (Colima, Rancher, a rootless socket)
// the test has to adopt the endpoint the docker CLI's current context resolves to.
func useAmbientDocker(t *testing.T) {
	t.Helper()
	p := &DockerProvider{}
	if p.Status(context.Background()).Available {
		return
	}
	out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		t.Skipf("docker not available (context inspect failed): %v", err)
	}
	host := strings.TrimSpace(string(out))
	if host == "" {
		t.Skip("docker not available (empty context endpoint)")
	}
	t.Setenv("DOCKER_HOST", host)
	if st := p.Status(context.Background()); !st.Available {
		t.Skipf("docker daemon not reachable at %s: %s", host, st.Message)
	}
}

// TestDockerProviderLifecycleIntegration drives the whole provider against a live
// daemon: deploy, list, logs, stop/start/restart, then remove. Every one of those
// calls goes through the Docker SDK, so a compile-clean but semantically wrong
// option struct (a filter that matches nothing, a stats read that never one-shots,
// an inspect that reads the wrong field) shows up here and nowhere else.
//
// It never touches a pre-existing container: the slug is unique per run and the
// deferred cleanup removes only what this test created.
func TestDockerProviderLifecycleIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping docker integration test in -short mode")
	}
	useAmbientDocker(t)

	p := &DockerProvider{}
	// The LAN fence has its own live test (TestFenceIntegration); this one is about
	// the container itself, so it runs on the default bridge.
	p.SetIsolationSetting(func() string { return "off" })
	ctx := context.Background()

	if st := p.Status(ctx); st.Version == "" || !strings.Contains(st.Version, " / ") {
		t.Fatalf("Status.Version should be %q, got %q", "<api> / <server>", st.Version)
	}

	const probeImage = "busybox:1.37.0" // pinned tag, never :latest

	// Pull before deploying so a daemon that cannot run this image skips the test
	// instead of failing it. The release workflow runs go test on windows-latest,
	// where Docker is up but serving Windows containers.
	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	err = pullImage(ctx, cli, probeImage, nil)
	cli.Close()
	if err != nil {
		t.Skipf("could not pull %s: %v", probeImage, err)
	}

	slug := fmt.Sprintf("lifecycle%d", time.Now().UnixNano())
	volume := slug + "-data"
	spec := DeploySpec{
		Slug: slug,
		Service: catalog.Service{
			Name: "lifecycle probe",
			Docker: catalog.DockerConfig{
				Image: probeImage,
				// PID 1 ignores signals it has no handler for, so a bare sleep would
				// sit through Stop's SIGTERM and cost the full 20s timeout twice.
				// The trap gives the shell a handler, so Stop and Restart return at once.
				//
				// It also leaves proof. The handler writes a file into the service's
				// own volume, and the next start says out loud whether it found one.
				// Only a container that was asked to stop can run its handler; a
				// SIGKILL leaves nothing. That is the only way to tell, from outside,
				// that a redeploy or a remove really stopped the old container before
				// replacing it — which is what a Storj node needs to flush.
				Command: "sh -c '" + probeScript + "'",
				Volumes: []string{volume + ":/data"},
			},
		},
	}
	defer func() {
		// Best effort: the happy path already removed it.
		_ = p.Remove(context.Background(), slughold.MintForTest(slug), slug, RemoveOptions{DeleteData: true, AllowCritical: true})
	}()

	var progress []string
	info, err := p.Deploy(ctx, slughold.MintForTest(spec.Slug), spec, func(line string) { progress = append(progress, line) })
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if info.Name != containerName(slug) || info.ContainerID == "" {
		t.Fatalf("Deploy returned %+v", info)
	}
	if len(progress) == 0 {
		t.Fatal("Deploy reported no progress lines, so the image-pull stream was not decoded")
	}

	// The hardening has to survive the round trip to the daemon. buildHostConfig can
	// be unit-tested, but only the daemon can say it ACCEPTED the options and applied
	// them — a runtime that quietly dropped cap_drop would pass every unit test and
	// still run these third-party images with the full default capability set.
	assertHardened(t, ctx, containerName(slug))

	// List has to find it through the managed-label filter.
	var found *ContainerInfo
	for _, c := range mustList(t, p, ctx) {
		if c.Slug == slug {
			found = &c
			break
		}
	}
	if found == nil {
		t.Fatal("List did not return the container just deployed")
	}
	if found.Status != "running" {
		t.Fatalf("expected the container to be running, got %q", found.Status)
	}
	if found.MemoryMB <= 0 {
		t.Fatalf("expected a memory reading, got %v MB", found.MemoryMB)
	}

	logs, err := p.Logs(ctx, slug, 50)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if !strings.Contains(logs, logMarker) {
		t.Fatalf("Logs did not return the container's output, got %q", logs)
	}

	// A fresh volume: nothing stopped it before, so the first start finds no marker.
	if verdicts := waitForStartupVerdicts(t, p, ctx, slug, 1); verdicts[0] != killedMarker {
		t.Fatalf("a first start on an empty volume reported %q", verdicts[0])
	}

	if err := p.Stop(ctx, slughold.MintForTest(slug), slug, 0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := p.Start(ctx, slughold.MintForTest(slug), slug); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Two starts now, and the second one has to have seen the handler's file: Stop is
	// a graceful stop, not a kill.
	if verdicts := waitForStartupVerdicts(t, p, ctx, slug, 2); verdicts[1] != gracefulMarker {
		t.Fatalf("Stop killed the container instead of asking it to stop: the next start reported %q", verdicts[1])
	}

	if err := p.Restart(ctx, slughold.MintForTest(slug), slug, 0); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	// Three starts, the third after a Restart. Waiting for it also guarantees the
	// container has consumed its marker file before the redeploy below, so the next
	// assertion can only be satisfied by a marker THAT redeploy caused.
	if verdicts := waitForStartupVerdicts(t, p, ctx, slug, 3); verdicts[2] != gracefulMarker {
		t.Fatalf("Restart killed the container instead of asking it to stop: the next start reported %q", verdicts[2])
	}

	// A redeploy keeps the data where it already is. A spec naming a different volume
	// is the exact shape of the bug this closes: seen live on the web side, a redeploy
	// moved a Mysterium node off its own directory onto the catalog's volume and it
	// came back as a different node, with no reputation and its earnings stranded.
	moved := spec
	moved.Service.Docker.Volumes = []string{volume + "-elsewhere:/data"}
	if _, err := p.Deploy(ctx, slughold.MintForTest(moved.Slug), moved, nil); err != nil {
		t.Fatalf("Deploy (redeploy onto another volume): %v", err)
	}
	if source := liveMountSource(t, ctx, containerName(slug), "/data"); source != volume {
		t.Fatalf("the redeploy moved the service's data: /data is now %q, want %q", source, volume)
	}
	// The replacement is a brand-new container, so its log holds exactly one verdict,
	// about the container it replaced. A redeploy that force-removed the old one
	// instead of stopping it first leaves no marker for this to find.
	if verdicts := waitForStartupVerdicts(t, p, ctx, slug, 1); verdicts[0] != gracefulMarker {
		t.Fatalf("the redeploy killed the running container instead of stopping it: the replacement reported %q", verdicts[0])
	}

	// PlanRemoval reads the inspect response, and Remove deletes the named volume it
	// reports — but only when asked to.
	plan, err := p.PlanRemoval(ctx, slug, map[string]string{})
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	if len(plan.Volumes) != 1 || plan.Volumes[0].Source != volume {
		t.Fatalf("expected the named volume %q in the plan, got %+v", volume, plan.Volumes)
	}
	if plan.Volumes[0].Critical {
		t.Fatal("a volume the catalog does not mark critical was reported as critical")
	}

	// A default Remove keeps the data: the volume has to survive it, because that is
	// the whole point — a user tidying up a service must not lose a node identity.
	if err := p.Remove(ctx, slughold.MintForTest(slug), slug, RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatalf("Remove (keep data): %v", err)
	}
	if !volumeExists(t, ctx, volume) {
		t.Fatal("Remove deleted the named volume even though DeleteData was false")
	}

	// Redeploy onto the surviving volume, then prove the two guards on deleting it.
	if _, err := p.Deploy(ctx, slughold.MintForTest(spec.Slug), spec, nil); err != nil {
		t.Fatalf("Deploy (second): %v", err)
	}
	// Keeping the data is only worth anything if the data is consistent, so the
	// Remove above had to stop the container before deleting it. Same proof: this
	// container is new, and the marker it finds can only have come from that stop.
	if verdicts := waitForStartupVerdicts(t, p, ctx, slug, 1); verdicts[0] != gracefulMarker {
		t.Fatalf("Remove killed the container mid-write instead of stopping it: the next deploy reported %q", verdicts[0])
	}

	// Marked critical, no explicit yes: refused, and nothing removed.
	critical := map[string]string{"/data": "the probe's irreplaceable state"}
	err = p.Remove(ctx, slughold.MintForTest(slug), slug, RemoveOptions{DeleteData: true, Critical: critical})
	if err == nil {
		t.Fatal("Remove deleted a volume the catalog marks unrecoverable without an explicit yes")
	}
	if !strings.Contains(err.Error(), volume) {
		t.Fatalf("the refusal should name the volume that would be lost, got %q", err)
	}
	if !volumeExists(t, ctx, volume) {
		t.Fatal("the refused Remove deleted the volume anyway")
	}
	var stillThere bool
	for _, c := range mustList(t, p, ctx) {
		if c.Slug == slug {
			stillThere = true
		}
	}
	if !stillThere {
		t.Fatal("the refused Remove removed the container, so the refusal came too late")
	}

	// With the explicit yes, the container and the volume both go.
	if err := p.Remove(ctx, slughold.MintForTest(slug), slug, RemoveOptions{DeleteData: true, Critical: critical, AllowCritical: true}); err != nil {
		t.Fatalf("Remove (delete data): %v", err)
	}
	if volumeExists(t, ctx, volume) {
		t.Fatal("the named volume survived a Remove that was explicitly told to delete it")
	}
	for _, c := range mustList(t, p, ctx) {
		if c.Slug == slug {
			t.Fatal("the container is still listed after Remove")
		}
	}
}

// assertHardened reads the container back off the live daemon and checks the policy
// actually landed: all capabilities dropped, no-new-privileges set, a PID ceiling, and
// the catalog's stop timeout recorded on the container so Stop can find it later.
func assertHardened(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	defer cli.Close()
	result, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatalf("ContainerInspect: %v", err)
	}
	hostConfig := result.Container.HostConfig
	if hostConfig == nil {
		t.Fatal("the daemon returned no HostConfig")
	}
	if !slices.Contains(hostConfig.CapDrop, "ALL") {
		t.Fatalf("the live container did not drop its capabilities: CapDrop=%v", hostConfig.CapDrop)
	}
	if !slices.Contains(hostConfig.SecurityOpt, "no-new-privileges:true") {
		t.Fatalf("the live container has SecurityOpt=%v, want no-new-privileges", hostConfig.SecurityOpt)
	}
	if hostConfig.PidsLimit == nil || *hostConfig.PidsLimit != defaultPidsLimit {
		t.Fatalf("the live container has PidsLimit=%v, want %d", hostConfig.PidsLimit, defaultPidsLimit)
	}
	if hostConfig.Privileged {
		t.Fatal("the live container is privileged")
	}
	cfg := result.Container.Config
	if cfg == nil || cfg.StopTimeout == nil || *cfg.StopTimeout != defaultStopTimeout {
		t.Fatalf("the live container did not record its stop timeout: %v", cfg)
	}
}

// liveMountSource asks the daemon what a running container actually has mounted at a
// container path — the named volume, or the host folder for a bind.
func liveMountSource(t *testing.T, ctx context.Context, name, target string) string {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	defer cli.Close()
	mounts, err := managedContainerMounts(ctx, cli, name)
	if err != nil {
		t.Fatalf("managedContainerMounts: %v", err)
	}
	for _, m := range mounts {
		if m.Destination != target {
			continue
		}
		if m.Type == mount.TypeVolume {
			return m.Name
		}
		return m.Source
	}
	return ""
}

// volumeExists asks the daemon whether a named volume is still there.
func volumeExists(t *testing.T, ctx context.Context, name string) bool {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	defer cli.Close()
	_, err = cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	return err == nil
}

// THE RULE: the per-architecture image the catalog declares is the one that gets
// pulled, created and recorded.
//
// traffmonetizer/cli_v2 publishes its two real ARM builds as separate tags and labels
// every one of them linux/amd64, so Docker cannot pick them from the manifest. The
// override existed in the catalog, the Go structs parsed it, and the deploy path used
// docker.image regardless — a Raspberry Pi got an x86-64 binary that dies with "exec
// format error", after a deploy that looked like it worked.
//
// The entry here names an image that CANNOT be pulled and overrides it for every
// architecture family. If the override is ignored the pull fails, so this cannot pass
// on a build that dropped it.
func TestDeployUsesThePerArchImageIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping docker integration test in -short mode")
	}
	useAmbientDocker(t)

	p := &DockerProvider{}
	// The LAN fence has its own live test (TestFenceIntegration); this one is about
	// the container itself, so it runs on the default bridge.
	p.SetIsolationSetting(func() string { return "off" })
	ctx := context.Background()

	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	facts := daemonFacts(ctx, cli)
	const probeImage = "busybox:1.37.0" // pinned tag, never :latest
	err = pullImage(ctx, cli, probeImage, nil)
	cli.Close()
	if err != nil {
		t.Skipf("could not pull %s: %v", probeImage, err)
	}
	if ArchFamily(facts.Architecture) == "" {
		t.Skipf("the daemon reports %q, which is not one of the three families this maps", facts.Architecture)
	}

	slug := fmt.Sprintf("archpick%d", time.Now().UnixNano())
	spec := DeploySpec{
		Slug: slug,
		Service: catalog.Service{
			Name: "per-arch probe",
			Docker: catalog.DockerConfig{
				Image: "cashpilot.invalid/no-such-image:0",
				ImageByArch: map[string]string{
					"amd64": probeImage,
					"arm64": probeImage,
					"arm":   probeImage,
				},
				Command: "sh -c 'trap exit TERM; sleep 3600 & wait'",
			},
		},
	}
	defer func() { _ = p.Remove(context.Background(), slughold.MintForTest(slug), slug, RemoveOptions{}) }()

	info, err := p.Deploy(ctx, slughold.MintForTest(spec.Slug), spec, nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	// The deployment record has to carry the image that actually runs, or the app's
	// "your image is out of date" check compares against something that was never
	// deployed.
	if info.Image != probeImage {
		t.Fatalf("the deployment records image %q, want the per-architecture %q", info.Image, probeImage)
	}
	if running := liveImage(t, ctx, containerName(slug)); running != probeImage {
		t.Fatalf("the container runs %q, want the per-architecture %q", running, probeImage)
	}
}

// liveImage asks the daemon which image a container was created from.
func liveImage(t *testing.T, ctx context.Context, name string) string {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatalf("dockerClient: %v", err)
	}
	defer cli.Close()
	result, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatalf("ContainerInspect: %v", err)
	}
	if result.Container.Config == nil {
		t.Fatal("the daemon returned no Config")
	}
	return result.Container.Config.Image
}

// gracefulMarker and killedMarker are the two things the lifecycle probe can say when
// it starts: it found the file its own TERM handler writes, or it did not.
//
// A container only runs its handler when something asked it to stop. A forced removal
// is SIGKILL, and a killed process writes nothing. So a start that reports
// gracefulMarker is proof that whatever ended the PREVIOUS container asked first —
// which is the difference between a Storj node that flushed and one that comes back
// into an unclean-shutdown recovery.
const (
	gracefulMarker = "previous-stop-was-graceful"
	killedMarker   = "previous-stop-left-nothing"
	markerFile     = "/data/stopped-cleanly"
)

// probeScript is the lifecycle probe's shell: report and clear the marker, announce
// itself, then sit in a sleep that a TERM handler can interrupt. It is inside single
// quotes in the catalog entry, so the double quotes around the trap body survive
// tokenizeCommand as one argument.
const probeScript = "trap \"touch " + markerFile + "; exit 0\" TERM; " +
	"if [ -f " + markerFile + " ]; then echo " + gracefulMarker + "; rm -f " + markerFile + "; " +
	"else echo " + killedMarker + "; fi; " +
	"echo " + logMarker + "; sleep 3600 & wait"

// waitForStartupVerdicts reads the container's log until it holds want verdict lines,
// and returns them in order. Logs are not flushed the instant a container starts, so
// this polls rather than reading once.
func waitForStartupVerdicts(t *testing.T, p *DockerProvider, ctx context.Context, slug string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var verdicts []string
	for {
		logs, err := p.Logs(ctx, slug, 200)
		if err != nil {
			t.Fatalf("Logs: %v", err)
		}
		verdicts = verdicts[:0]
		// Contains, not equality: a non-TTY container's log stream is multiplexed and
		//each frame carries an 8-byte header, so the marker is never the whole line.
		for _, line := range strings.Split(logs, "\n") {
			switch {
			case strings.Contains(line, gracefulMarker):
				verdicts = append(verdicts, gracefulMarker)
			case strings.Contains(line, killedMarker):
				verdicts = append(verdicts, killedMarker)
			}
		}
		if len(verdicts) >= want {
			return verdicts
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited for %d startup verdicts from %s, saw %v", want, slug, verdicts)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// logMarker is the line the lifecycle probe echoes, so the Logs assertion cannot
// pass on some unrelated container output.
const logMarker = "cashpilot-lifecycle-probe-ready"

func mustList(t *testing.T, p *DockerProvider, ctx context.Context) []ContainerInfo {
	t.Helper()
	out, err := p.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return out
}

func TestFilterLinesKeepsTheNewestMatchesIncludingAnUnterminatedLast(t *testing.T) {
	in := "a manual:false\nb hole\nc manual:false\nd manual:true"
	got, err := filterLines(strings.NewReader(in), regexp.MustCompile("manual"), 2)
	if err != nil || got != "c manual:false\nd manual:true" {
		t.Fatalf("filterLines = %q, %v", got, err)
	}
}

func TestFilterLinesSurvivesALineLongerThanItsBuffer(t *testing.T) {
	in := "x manual:false\n" + strings.Repeat("y", 3<<20) + " manual:huge\nz manual:true\n"
	got, err := filterLines(strings.NewReader(in), regexp.MustCompile("manual:(false|true)"), 10)
	if err != nil || got != "x manual:false\nz manual:true" {
		t.Fatalf("filterLines = %.80q, %v", got, err)
	}
}
