package catalog

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// docker.volume_per_copy is held to the web catalog's rules
// (app/catalog.py validate_volume_per_copy): named volumes only, never with
// critical_volumes, and only with volumes at all. A block that breaks one is
// dropped at load, so its copies fall back to one per machine.
func TestVolumePerCopyIsDroppedWhereTheWebCatalogRefusesIt(t *testing.T) {
	cases := map[string]struct {
		docker DockerConfig
		keep   bool
	}{
		"named volume":      {DockerConfig{Volumes: []string{"tm-data:/var/lib/tm"}, VolumePerCopy: true}, true},
		"no volumes":        {DockerConfig{VolumePerCopy: true}, false},
		"host folder":       {DockerConfig{Volumes: []string{"/srv/tm:/var/lib/tm"}, VolumePerCopy: true}, false},
		"form field":        {DockerConfig{Volumes: []string{"${DIR}:/var/lib/tm"}, VolumePerCopy: true}, false},
		"relative folder":   {DockerConfig{Volumes: []string{"./tm:/var/lib/tm"}, VolumePerCopy: true}, false},
		"relative target":   {DockerConfig{Volumes: []string{"tm-data:var/lib/tm"}, VolumePerCopy: true}, false},
		"no target":         {DockerConfig{Volumes: []string{"tm-data"}, VolumePerCopy: true}, false},
		"name with a space": {DockerConfig{Volumes: []string{"tm data:/var/lib/tm"}, VolumePerCopy: true}, false},
		"name from a field": {DockerConfig{Volumes: []string{"tm-${ID}:/var/lib/tm"}, VolumePerCopy: true}, false},
		"windows folder":    {DockerConfig{Volumes: []string{"C:/data:/var/lib/tm"}, VolumePerCopy: true}, false},
		"windows backslash": {DockerConfig{Volumes: []string{`C:\data:/var/lib/tm`}, VolumePerCopy: true}, false},
		"unknown mode":      {DockerConfig{Volumes: []string{"tm-data:/var/lib/tm:/x"}, VolumePerCopy: true}, false},
		"read-only target":  {DockerConfig{Volumes: []string{"tm_data.1:/var/lib/tm:ro"}, VolumePerCopy: true}, true},
		"one of two named":  {DockerConfig{Volumes: []string{"tm-data:/a", "~/tm:/b"}, VolumePerCopy: true}, false},
		"critical volume": {DockerConfig{Volumes: []string{"tm-data:/var/lib/tm"}, VolumePerCopy: true,
			CriticalVolumes: []CriticalVolume{{Target: "/var/lib/tm", Holds: "the id"}}}, false},
	}
	for name, c := range cases {
		svc := Service{Slug: "x", Docker: c.docker}
		normalize(&svc)
		if svc.Docker.VolumePerCopy != c.keep || svc.Docker.PerCopyVolumes() != c.keep {
			t.Errorf("%s: volume_per_copy kept = %v, want %v", name, svc.Docker.VolumePerCopy, c.keep)
		}
		// A Service built in code, never normalised, is held to the same rules.
		if (Service{Docker: c.docker}).Docker.PerCopyVolumes() != c.keep {
			t.Errorf("%s: PerCopyVolumes on the raw entry = %v, want %v", name, !c.keep, c.keep)
		}
	}
}

func TestCopyNMountsItsOwnNamedVolume(t *testing.T) {
	if got := CopyVolumeName("tm-data", 1); got != "tm-data" {
		t.Errorf("copy 1's volume is %q, want tm-data unchanged", got)
	}
	if got := CopyVolumeName("tm-data", 2); got != "tm-data-2" {
		t.Errorf("copy 2's volume is %q, want tm-data-2", got)
	}
	d := DockerConfig{Volumes: []string{"tm-data:/var/lib/tm", "tm-cache:/cache:ro"}, VolumePerCopy: true}
	if got := d.CopyVolumes(1); !slices.Equal(got, d.Volumes) {
		t.Errorf("copy 1 mounts %v, want the catalog's %v", got, d.Volumes)
	}
	if got, want := d.CopyVolumes(3), []string{"tm-data-3:/var/lib/tm", "tm-cache-3:/cache:ro"}; !slices.Equal(got, want) {
		t.Errorf("copy 3 mounts %v, want %v", got, want)
	}
	if got := d.OwnCopyVolumes(1); got != nil {
		t.Errorf("copy 1 owns %v; its volumes are the service's", got)
	}
	if got, want := d.OwnCopyVolumes(2), []string{"tm-data-2", "tm-cache-2"}; !slices.Equal(got, want) {
		t.Errorf("copy 2 owns %v, want %v", got, want)
	}
	shared := DockerConfig{Volumes: []string{"tm-data:/var/lib/tm"}}
	if got := shared.CopyVolumes(2); !slices.Equal(got, shared.Volumes) || shared.OwnCopyVolumes(2) != nil {
		t.Errorf("an entry without volume_per_copy renamed its volumes for copy 2: %v", got)
	}
}

// The vendored Traffmonetizer entry is the one that sets it.
func TestTraffmonetizerGivesEachCopyItsOwnVolume(t *testing.T) {
	c, err := LoadEmbedded(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	tm, ok := c.Get("traffmonetizer")
	if !ok {
		t.Fatal("traffmonetizer is not in the catalog")
	}
	if !tm.Docker.PerCopyVolumes() || !slices.Equal(tm.Docker.OwnCopyVolumes(2), []string{"traffmonetizer-data-2"}) {
		t.Fatalf("traffmonetizer docker = %+v", tm.Docker)
	}
}

// Copy N mounts "<name>-N", so no declared volume may be another's copy name,
// and no name may appear twice, as app/catalog.py validate_volume_per_copy.
func TestVolumePerCopyRefusesNamesThatCollideAcrossCopies(t *testing.T) {
	cases := map[string]struct {
		volumes []string
		keep    bool
	}{
		"a copy's name":       {[]string{"tm-data:/a", "tm-data-2:/b"}, false},
		"any copy, any order": {[]string{"tm-data-17:/b", "tm-data:/a"}, false},
		"one name twice":      {[]string{"tm-data:/a", "tm-data:/b"}, false},
		"two plain names":     {[]string{"tm-data:/a", "tm-cache:/b"}, true},
		"not a copy number":   {[]string{"tm-data:/a", "tm-data-b:/b"}, true},
		"alone":               {[]string{"tm-data-2:/a"}, true},
	}
	for name, c := range cases {
		d := DockerConfig{Volumes: c.volumes, VolumePerCopy: true}
		if d.PerCopyVolumes() != c.keep {
			t.Errorf("%s: PerCopyVolumes = %v, want %v (%s)", name, !c.keep, c.keep, d.volumePerCopyProblem())
		}
	}
}
