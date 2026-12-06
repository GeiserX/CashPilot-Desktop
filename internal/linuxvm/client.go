package linuxvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

// ReadTimeout bounds a whole read of the guest's worker, dial included
// (design "The network path"). Writes (step 5) keep workerapi's deploy and
// removal timeouts, so it is never set on the http.Client.
const ReadTimeout = 2 * time.Second

// maxReplyBytes caps every reply, as workerapi caps deploys.
const maxReplyBytes = 1 << 20

// Target is the one address Desktop sends the key to. It comes only from
// root's install.json, never from anything the guest reports.
type Target struct {
	NetBase string
	URL     string     // http://<net_base>.6:8081
	VH      netip.Addr // <net_base>.5, the host end of the veth
	VN      netip.Addr // <net_base>.6, the namespace end
}

var netBaseRe = regexp.MustCompile(`^10\.[0-9]{1,3}\.[0-9]{1,2}$`)

// TargetOf checks install.json's worker_url against its net_base, as
// derive_net makes them (:192-202). The script's own reader falls back to
// 10.213.0 on a bad net_base (:2441); Desktop refuses instead, so the key
// never goes anywhere root did not name exactly.
func TargetOf(in Install) (Target, error) {
	if !netBaseRe.MatchString(in.NetBase) {
		return Target{}, fmt.Errorf("install.json: net_base %q is not 10.x.y", in.NetBase)
	}
	vh, err1 := netip.ParseAddr(in.NetBase + ".5")
	vn, err2 := netip.ParseAddr(in.NetBase + ".6")
	if err1 != nil || err2 != nil {
		return Target{}, fmt.Errorf("install.json: net_base %q is not an address", in.NetBase)
	}
	want := "http://" + in.NetBase + ".6:" + strconv.Itoa(WorkerPort)
	if in.WorkerURL != want {
		return Target{}, fmt.Errorf("install.json: worker_url %q is not %s", in.WorkerURL, want)
	}
	return Target{NetBase: in.NetBase, URL: want, VH: vh, VN: vn}, nil
}

// errBadKey marks a worker.key that Desktop refuses to send.
var errBadKey = errors.New("worker.key")

var keyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ReadKey reads worker.key fresh, on every call: Desktop keeps no copy. It
// must be a regular file (no symlink) owned by uid with no group or other
// access (root makes it 0400), and hold exactly 43 base64url characters with
// no newline, which root also checks before each of its own calls (:2711-2720).
func ReadKey(path string, uid int) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errBadKey, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%w is not a regular file", errBadKey)
	}
	if owner, ok := fileOwner(fi); !ok || owner != uid {
		return "", fmt.Errorf("%w is not owned by this user", errBadKey)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w is readable by others (mode %v)", errBadKey, fi.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errBadKey, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errBadKey, err)
	}
	if !keyRe.Match(b) {
		return "", fmt.Errorf("%w does not hold exactly 43 base64url characters", errBadKey)
	}
	return string(b), nil
}

// errWrongTarget is a dial to anything but the target. It is a dial error, so
// workerapi reads it as "never reached the worker", not as "may still run".
var errWrongTarget = errors.New("the Secure VM's client dials only the guest's worker")

// NewTransport is the client's transport: no proxy, so the key never goes to
// the user's environment proxy (10.213.0.6 is not loopback); no keep-alive;
// small headers; no timeout of its own, so a write keeps workerapi's; and a dial that refuses any address but VN:8081 before dial
// runs. dial is the device-bound dialer in the product.
func NewTransport(t Target, dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Transport {
	want := netip.AddrPortFrom(t.VN, WorkerPort).String()
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != want || (network != "tcp" && network != "tcp4") {
				return nil, &net.OpError{Op: "dial", Net: network, Err: errWrongTarget}
			}
			return dial(ctx, "tcp4", addr)
		},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 << 10,
		// No ResponseHeaderTimeout: a checked deploy answers only once its
		// container runs. Reads get their 2 s from the request's context.
	}
}

// DeviceDial is the product dialer: bound to the device cpvm-host and to the
// source VH_IP, over IPv4. A VPN's policy routing cannot send it out another
// interface, and with the veth gone the bind fails before any byte is sent.
func DeviceDial(t Target) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := bindDialer(t.VH, VethHost)
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		return d.DialContext(ctx, "tcp4", addr)
	}
}

// Client reads the guest's worker. Reads are strict: only 200, a capped
// body, nothing after the document, and the fields the page relies on.
type Client struct {
	Target  Target
	KeyPath string
	UID     int
	HTTP    *http.Client
}

// NewClient is a client over tr. It never follows a redirect, so a 3xx is
// an answer, and refused.
func NewClient(t Target, keyPath string, uid int, tr http.RoundTripper) *Client {
	return &Client{Target: t, KeyPath: keyPath, UID: uid, HTTP: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// NewDeviceClient is the product client: NewTransport over DeviceDial.
func NewDeviceClient(t Target, keyPath string, uid int) *Client {
	return NewClient(t, keyPath, uid, NewTransport(t, DeviceDial(t)))
}

// WorkerStatus is what GET /api/status says (app/worker_api.py:3060).
type WorkerStatus struct {
	Name            string
	ClientID        string
	DockerAvailable bool
}

// Status asks the worker who it is and whether its Docker is ready.
func (c *Client) Status(ctx context.Context) (WorkerStatus, error) {
	var out struct {
		Name            string  `json:"name"`
		ClientID        *string `json:"client_id"`
		DockerAvailable *bool   `json:"docker_available"`
	}
	if err := c.get(ctx, "/api/status", &out); err != nil {
		return WorkerStatus{}, err
	}
	if out.ClientID == nil || *out.ClientID == "" {
		return WorkerStatus{}, errors.New("the worker's status has no client_id")
	}
	if out.DockerAvailable == nil {
		return WorkerStatus{}, errors.New("the worker's status has no docker_available")
	}
	return WorkerStatus{Name: out.Name, ClientID: *out.ClientID, DockerAvailable: *out.DockerAvailable}, nil
}

// Container is one entry of GET /api/containers.
type Container struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Image       string `json:"image"`
	ContainerID string `json:"container_id"`
	DeployedBy  string `json:"deployed_by"`
}

// shortIDRe is Docker's short id: /api/containers carries c.short_id
// (app/orchestrator.py:6808), 12 hex digits. A deploy reply carries the full
// 64 (workerapi.ContainerRef); each is checked against its own length.
var shortIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Containers lists the guest's containers. The worker serves an inventory up
// to 600 s old, and [] when Docker cannot list, so a listing only ever shows
// a container; it never proves one absent. Every entry must carry a 12-hex
// container_id and the name cashpilot-<slug>, or the whole listing is
// refused: an entry the page cannot trust is not quietly dropped.
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	var out []Container
	if err := c.get(ctx, "/api/containers", &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("the worker's container list is not a list")
	}
	for _, e := range out {
		if !shortIDRe.MatchString(e.ContainerID) {
			return nil, fmt.Errorf("container %q has the id %q, not 12 hex digits", e.Name, e.ContainerID)
		}
		if e.Slug == "" || e.Name != "cashpilot-"+e.Slug {
			return nil, fmt.Errorf("container %q is not named cashpilot-<slug> for slug %q", e.Name, e.Slug)
		}
	}
	return out, nil
}

// WorkerAPI is a workerapi.Client on the same transport, with the key read
// now, for the writes placement makes (step 5). Its own timeouts apply.
func (c *Client) WorkerAPI() (*workerapi.Client, error) {
	key, err := ReadKey(c.KeyPath, c.UID)
	if err != nil {
		return nil, err
	}
	return &workerapi.Client{BaseURL: c.Target.URL, Key: key, HTTP: c.HTTP}, nil
}

// DeployState asks the worker whether cashpilot-<slug> exists now. It is a
// read, so it gets ReadTimeout, whatever workerapi's own default is.
func (c *Client) DeployState(ctx context.Context, slug string) (workerapi.DeployTargetState, error) {
	w, err := c.WorkerAPI()
	if err != nil {
		return workerapi.DeployTargetState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	return w.DeployState(ctx, slug)
}

// DeployChecked sends one checked deploy. It is a write: only timeout bounds
// it, never ReadTimeout, because the worker answers once the container runs.
// A reply whose container_id is not a full Docker ID is not a success the
// page can record, so it reads as unknown: the earner may still run.
func (c *Client) DeployChecked(ctx context.Context, slug string, spec workerapi.DeploySpec, timeout time.Duration) (workerapi.DeployResult, error) {
	w, err := c.WorkerAPI()
	if err != nil {
		return workerapi.DeployResult{}, err
	}
	res, err := w.DeployChecked(ctx, slug, spec, timeout)
	if err != nil {
		return res, err
	}
	if res.ContainerID == workerapi.NoContainer || !workerapi.ContainerRef(res.ContainerID) {
		return workerapi.DeployResult{}, &workerapi.Error{Status: http.StatusOK, Unknown: true, Message: i18n.T("go.linuxvm.badContainerID")}
	}
	return res, nil
}

// RemoveReply is what the worker answered a DELETE of a service.
type RemoveReply struct {
	// Status is the HTTP status; 0 when no answer came.
	Status int
	// Removed is true only for a 200 that says "removed" with no
	// proxied_error: the worker removed the service and all its copies.
	Removed bool
	// ProxiedError is the worker's own words when it removed the service
	// but could not say its proxied copies are gone.
	ProxiedError string
}

// Remove sends DELETE /api/containers/{slug} and reads the answer, which
// workerapi's Command discards. It reads the key fresh, goes over the same
// device-bound transport, and has the worker's removal timeout. Any answer
// but 200 comes back with its status and an error; a 200 comes back with
// nil, and Removed says whether it is done.
func (c *Client) Remove(ctx context.Context, slug string) (RemoveReply, error) {
	key, err := ReadKey(c.KeyPath, c.UID)
	if err != nil {
		return RemoveReply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, workerapi.CommandTimeout(workerapi.CommandRemove, 0, false))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.Target.URL+"/api/containers/"+url.PathEscape(slug), nil)
	if err != nil {
		return RemoveReply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return RemoveReply{}, err
	}
	defer resp.Body.Close()
	out := RemoveReply{Status: resp.StatusCode}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return out, err
	}
	if len(raw) > maxReplyBytes {
		return out, fmt.Errorf("DELETE answered more than %d bytes", maxReplyBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return out, errors.New(i18n.T("go.linuxvm.removeAnswered", "status", resp.StatusCode))
	}
	var body struct {
		Status       string `json:"status"`
		ProxiedError *any   `json:"proxied_error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return out, fmt.Errorf("DELETE: %w", err)
	}
	if body.ProxiedError != nil && *body.ProxiedError != nil {
		text, _ := (*body.ProxiedError).(string)
		out.ProxiedError = oneLine(text)
		if out.ProxiedError == "" {
			out.ProxiedError = "?"
		}
	}
	out.Removed = body.Status == "removed" && out.ProxiedError == ""
	return out, nil
}

// oneLine is a worker's text as one printable line of at most 300 runes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300])
	}
	return s
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	key, err := ReadKey(c.KeyPath, c.UID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Target.URL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s answered %s", path, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxReplyBytes {
		return fmt.Errorf("GET %s answered more than %d bytes", path, maxReplyBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("GET %s: trailing data after the document", path)
	}
	return nil
}
