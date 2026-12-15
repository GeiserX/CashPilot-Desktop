package runtime

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
)

// Removing a service must not be able to destroy something that cannot be got back.
//
// Some of these services keep their whole identity on disk: a Mysterium keystore, a
// Storj node identity whose ID is proof-of-work bound and takes hours to regenerate and
// whose loss forfeits the held payout balance. There is no server-side copy and no
// backup. Until now Remove deleted every named volume the container had, with one
// confirm that said "and its Docker volumes" — so a user tidying up a service they
// meant to redeploy next week destroyed the node instead.
//
// So: removing a service removes the CONTAINER. The data stays unless the user asks for
// it separately, and asking for the volumes the catalog marks unrecoverable takes one
// more explicit yes than asking for the rest.

// RemoveOptions is how far a Remove is allowed to go.
type RemoveOptions struct {
	// DeleteData also deletes the named volumes the container mounts. Default false:
	// the container goes, the data stays, and deploying the service again picks it
	// back up. Host folders (bind mounts) are never touched either way.
	DeleteData bool

	// Critical maps container paths whose contents cannot be recovered to a plain
	// sentence saying what is lost. A nil map means nobody could say — no catalog
	// entry for this service — and is treated as "assume every volume is critical",
	// because an unknown must never quietly unlock an irreversible delete. An empty
	// non-nil map means the catalog was read and declared none.
	Critical map[string]string

	// AllowCritical is the separate, explicit yes to destroying the volumes named in
	// Critical. Without it a delete that would touch one is refused and names it, so
	// the dangerous act cannot happen as a side effect of the ordinary one.
	AllowCritical bool

	// StopTimeout is the grace period, in seconds, the service's catalog entry asks
	// for. Remove stops the container before deleting it, and data that is being kept
	// has to be left consistent, so a storage node that asks for 300 seconds gets
	// them here too. 0 means the caller had no entry to read, and the runtime falls
	// back to what the container itself says.
	StopTimeout int

	// ContainerID, when set, is the one container of the service Remove takes,
	// by its ID: the Docker provider stops and removes that container and no
	// other, not the one that holds the service's name now, and leaves any
	// container set aside under that name. A container of that ID that is
	// gone answers not found. "" goes by the service's name, as the Remove
	// button does. The native runtime has no container to name, and ignores it.
	ContainerID string
}

// DataMount is one place a deployed service keeps data on this machine.
type DataMount struct {
	// Target is the path inside the container.
	Target string `json:"target"`
	// Source is the named volume, or the host folder for a bind mount.
	Source string `json:"source"`
	// Volume is true for a named Docker volume — the only kind Remove can delete.
	// A bind mount is a folder the user owns and is always left alone.
	Volume bool `json:"volume"`
	// Critical marks data that cannot be recovered if it is destroyed.
	Critical bool `json:"critical"`
	// Holds is what is lost, in plain words, for the confirmation the user reads.
	Holds string `json:"holds"`
}

// RemovalPlan is what removing a service would do, so the question put to the user can
// name the actual data rather than "and its Docker volumes".
type RemovalPlan struct {
	Slug string `json:"slug"`
	// Name is the container that will be removed.
	Name string `json:"name"`
	// Volumes are the named volumes that "delete the data too" would destroy.
	Volumes []DataMount `json:"volumes"`
	// Binds are host folders the service uses. They are never deleted; they are
	// reported so the user can see their data survives.
	Binds []DataMount `json:"binds"`
	// CatalogKnown is false when this service is no longer in the catalog, so nothing
	// could be checked for criticality and every volume is treated as irreplaceable.
	CatalogKnown bool `json:"catalogKnown"`
	// LeftWhenKept and LeftWhenDeleted are every volume still on this computer after
	// this removal, when the data is kept and when it is deleted (VolumesLeft): the
	// volumes of every container the removal takes that its removal does not delete.
	// The message after a removal names this list and nothing else. The services
	// Manager fills them, since it decides which volumes a copy takes.
	LeftWhenKept    []string `json:"leftWhenKept"`
	LeftWhenDeleted []string `json:"leftWhenDeleted"`
	// taken are the containers this removal takes, with what each mounts.
	taken []takenContainer
	// Routed is a service that runs only as its copy through a proxy: it has no
	// container of its own, and removing it keeps its volumes whatever is answered
	// (docs/proxies.md), so the owner is never asked to delete them.
	Routed bool `json:"routed"`
}

// removalRole is what one container a removal takes is to the service.
type removalRole int

const (
	// roleService is the service's container, or what a roll-back left set aside
	// in its place (removeWith).
	roleService removalRole = iota
	// roleSetAside is the service's container a deploy set aside beside the live one.
	roleSetAside
	// roleCopy is copy N, or what a roll-back left set aside in its place
	// (removeCopyWith).
	roleCopy
	// roleCopySetAside is copy N's container set aside beside the live copy.
	roleCopySetAside
	// roleProxied is the earner or the tunnel of a copy through a proxy
	// (removeAllProxied).
	roleProxied
)

// takenContainer is one container a removal takes, and what it mounts.
type takenContainer struct {
	role   removalRole
	copy   int // N for roleCopy
	mounts []container.MountPoint
}

// containerTakes is what removing one container of a service deletes of the volumes
// it mounts: its anonymous ones (anonymous, ContainerRemove's RemoveVolumes), and the
// ones it then deletes by name (named). deleteData is the owner's answer. ownCopy is
// what the caller deletes with copy N (services.Manager.copyVolumesToDelete), which
// carries that answer already, so a copy does not read deleteData.
//
// Every removal step takes its volumes by this, and the plan reads it too
// (VolumesLeft), so the volumes the plan says are left are the ones the removal
// leaves.
func containerTakes(role removalRole, deleteData bool, mounts []container.MountPoint, ownCopy []string) (anonymous bool, named []string) {
	switch role {
	case roleService:
		if !deleteData {
			return false, nil
		}
		return true, volumeNames(mounts)
	case roleSetAside:
		return deleteData, nil
	case roleCopy:
		return false, ownCopyVolumes(mounts, ownCopy)
	case roleProxied:
		// A proxied copy's own volumes stay whatever is answered (docs/proxies.md);
		// its tunnel's secrets are in an anonymous volume, which goes with it.
		return true, nil
	}
	return false, nil
}

// volumeNames are the volumes in mounts, named or anonymous.
func volumeNames(mounts []container.MountPoint) []string {
	var names []string
	for _, m := range mounts {
		if m.Type == mount.TypeVolume && m.Name != "" {
			names = append(names, m.Name)
		}
	}
	return names
}

// anonymousVolume reports whether name is a volume Docker or Podman made for an
// image's VOLUME path, which they name with 64 hex digits. ContainerRemove's
// RemoveVolumes deletes only those; a named volume survives it.
func anonymousVolume(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, r := range name {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			return false
		}
	}
	return true
}

// VolumesLeft is every volume still on this computer after this removal, with the
// data deleted or kept: each volume a container the removal takes mounts, unless
// removing one of them deletes it (containerTakes). ownCopy(n, deleteData) is what
// the removal deletes with copy n (services.Manager.copyVolumesToDelete). Sorted,
// and empty rather than nil.
func (p RemovalPlan) VolumesLeft(deleteData bool, ownCopy func(n int, deleteData bool) []string) []string {
	mounted := map[string]bool{}
	gone := map[string]bool{}
	for _, c := range p.taken {
		var own []string
		if c.role == roleCopy && ownCopy != nil {
			own = ownCopy(c.copy, deleteData)
		}
		anonymous, named := containerTakes(c.role, deleteData, c.mounts, own)
		for _, name := range volumeNames(c.mounts) {
			mounted[name] = true
			if anonymous && anonymousVolume(name) {
				gone[name] = true
			}
		}
		for _, name := range named {
			gone[name] = true
		}
	}
	left := make([]string, 0, len(mounted))
	for name := range mounted {
		if !gone[name] {
			left = append(left, name)
		}
	}
	sort.Strings(left)
	return left
}

// HasCritical reports whether deleting the data would destroy something unrecoverable.
func (p RemovalPlan) HasCritical() bool {
	for _, v := range p.Volumes {
		if v.Critical {
			return true
		}
	}
	return false
}

// unknownCriticalHolds is what the user is told when the service has left the catalog,
// so nothing can say whether its data matters.
func unknownCriticalHolds() string { return i18n.T("go.runtime.removal.unknownHolds") }

// CriticalTargets maps the container paths a catalog entry marks unrecoverable to what
// is lost if they are destroyed. The result is always non-nil, so a caller can tell
// "the catalog says none" (empty) from "nobody could say" (nil, which the caller
// supplies itself when there is no entry at all).
//
// Paths are normalised, because a catalog entry written "/app/identity/" has to match
// Docker's "/app/identity" or the guard fails open on the only irreversible path there
// is.
func CriticalTargets(svc catalog.Service) map[string]string {
	targets := make(map[string]string, len(svc.Docker.CriticalVolumes))
	for _, cv := range svc.Docker.CriticalVolumes {
		target := normaliseMountTarget(cv.Target)
		if target == "" {
			continue
		}
		targets[target] = strings.TrimSpace(cv.Holds)
	}
	return targets
}

// normaliseMountTarget strips a trailing slash so a catalog path and Docker's reported
// destination compare equal. Root is left alone.
func normaliseMountTarget(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "/" {
		return "/"
	}
	return strings.TrimRight(trimmed, "/")
}

// planFromMounts turns a live container's mounts plus the catalog's critical list into
// the plan the user is shown. critical is nil when nothing could be consulted, which
// marks every named volume critical.
func planFromMounts(slug, name string, mounts []container.MountPoint, critical map[string]string) RemovalPlan {
	plan := RemovalPlan{Slug: slug, Name: name, CatalogKnown: critical != nil}
	for _, m := range mounts {
		target := normaliseMountTarget(m.Destination)
		entry := DataMount{Target: target}
		if m.Type == mount.TypeVolume && m.Name != "" {
			entry.Source = m.Name
			entry.Volume = true
			if critical == nil {
				entry.Critical = true
				entry.Holds = unknownCriticalHolds()
			} else if holds, ok := critical[target]; ok {
				entry.Critical = true
				entry.Holds = holds
			}
			plan.Volumes = append(plan.Volumes, entry)
			continue
		}
		if m.Type == mount.TypeBind && m.Source != "" {
			entry.Source = m.Source
			if critical != nil {
				if holds, ok := critical[target]; ok {
					entry.Critical = true
					entry.Holds = holds
				}
			}
			plan.Binds = append(plan.Binds, entry)
		}
	}
	sort.Slice(plan.Volumes, func(i, j int) bool { return plan.Volumes[i].Target < plan.Volumes[j].Target })
	sort.Slice(plan.Binds, func(i, j int) bool { return plan.Binds[i].Target < plan.Binds[j].Target })
	return plan
}

// blockedCriticalVolumes returns the named volumes a delete would destroy that the
// caller has not explicitly agreed to lose.
func blockedCriticalVolumes(plan RemovalPlan, opts RemoveOptions) []DataMount {
	if !opts.DeleteData || opts.AllowCritical {
		return nil
	}
	var blocked []DataMount
	for _, v := range plan.Volumes {
		if v.Critical {
			blocked = append(blocked, v)
		}
	}
	return blocked
}

// RefuseCriticalLoss is the refusal Remove gives for this plan, or nil. Callers that
// touch anything before Remove (proxied copies) ask it first.
func RefuseCriticalLoss(slug string, plan RemovalPlan, opts RemoveOptions) error {
	if blocked := blockedCriticalVolumes(plan, opts); len(blocked) > 0 {
		return criticalRefusal(slug, blocked)
	}
	return nil
}

// criticalRefusal is the error a delete is refused with. It names every volume and what
// it holds, so the message is enough on its own to decide with — a bare refusal would
// send the user looking for the reason somewhere it is not written down.
func criticalRefusal(slug string, blocked []DataMount) error {
	parts := make([]string, 0, len(blocked))
	for _, v := range blocked {
		parts = append(parts, fmt.Sprintf("%s (%s): %s", v.Source, v.Target, v.Holds))
	}
	return errors.New(i18n.T("go.runtime.removal.critical", "slug", slug, "volumes", strings.Join(parts, "; ")))
}
