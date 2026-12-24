// Package proxmox reads a Proxmox VE cluster through its API, read-only and
// without anything installed in the guests: nodes, VMs (qemu) and containers
// (lxc) with their state and usage, and storage. Each node and guest gets a
// system monitor (type "pve") that follows the usual alert rules.
package proxmox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
)

// DestinationID is the outbound registry id of the Proxmox API.
const DestinationID = "proxmox"

var tokenIDRe = regexp.MustCompile(`^[^\s:/@!]+@[A-Za-z][A-Za-z0-9.\-_]+![A-Za-z][A-Za-z0-9.\-_]+$`)

// ValidTokenID accepts user@realm!tokenid, the form Proxmox shows.
func ValidTokenID(s string) bool { return tokenIDRe.MatchString(s) }

// NormFingerprint turns "AA:BB:…" (any case, with or without colons) into 64
// lower-case hex digits; ok is false when it is not a SHA-256 fingerprint.
func NormFingerprint(s string) (string, bool) {
	h := strings.ToLower(strings.NewReplacer(":", "", " ", "", "-", "").Replace(strings.TrimSpace(s)))
	if len(h) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", false
	}
	return h, true
}

// tlsConfig verifies the server against a pinned fingerprint, a CA, or the
// system roots. A pinned leaf skips the chain and name check on purpose:
// Proxmox's own certificate is self-signed and often names only the node.
func tlsConfig(fp, ca string) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	verifyByFingerprint := strings.TrimSpace(fp) != ""
	if verifyByFingerprint {
		want, ok := NormFingerprint(fp)
		if !ok {
			return nil, errors.New("the fingerprint is not a SHA-256 fingerprint")
		}
		// Go's own check is replaced, not dropped: VerifyConnection accepts
		// only the certificate with this exact SHA-256.
		tc.InsecureSkipVerify = true
		tc.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server sent no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(sum[:]) != want {
				return &FingerprintError{Got: Fingerprint(cs.PeerCertificates[0])}
			}
			return nil
		}
		return tc, nil
	}
	if strings.TrimSpace(ca) != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("the CA is not a PEM certificate")
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// Fingerprint is the certificate's SHA-256 as Proxmox shows it (AA:BB:…).
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

// FingerprintError: the server's certificate is not the pinned one.
type FingerprintError struct{ Got string }

func (e *FingerprintError) Error() string {
	return "the server's certificate does not match the fingerprint (it has " + e.Got + ")"
}

// Client talks to one Proxmox VE API with an API token.
type Client struct {
	base     string
	auth     string
	http     *http.Client
	out      *outbound.Registry
	optional bool
}

// NewClient builds a client for c; secret is the token's UUID, already opened.
func NewClient(c settings.Proxmox, secret string, out *outbound.Registry) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(c.URL))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("the address must be https://host:8006")
	}
	tc, err := tlsConfig(c.Fingerprint, c.CA)
	if err != nil {
		return nil, err
	}
	return &Client{
		base:     strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"),
		auth:     "PVEAPIToken=" + c.TokenID + "=" + strings.TrimSpace(secret),
		http:     out.NewClient(tc, 15*time.Second),
		out:      out,
		optional: Optional(c.URL),
	}, nil
}

// Optional: a Proxmox outside home is cut by airgap mode; one at home is not.
func Optional(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err != nil || !outbound.IsLocal(u.Hostname())
}

// APIError is an answer other than 2xx.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("Proxmox answered %d: %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("Proxmox answered %d", e.Status)
}

func (c *Client) get(ctx context.Context, path string, v any) error {
	return c.do(ctx, "GET", path, v)
}

// do makes one request; v nil ignores what the answer carries.
func (c *Client) do(ctx context.Context, method, path string, v any) error {
	req, err := http.NewRequest(method, c.base+"/api2/json"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	resp, err := c.out.DoWith(ctx, c.http, DestinationID, c.optional, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		// Proxmox puts the reason in the status line ("401 invalid token value").
		msg := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		return &APIError{Status: resp.StatusCode, Msg: msg}
	}
	if v == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("Proxmox's answer is not JSON: %w", err)
	}
	if len(env.Data) == 0 || bytes.Equal(env.Data, []byte("null")) {
		return errors.New("Proxmox's answer has no data")
	}
	return json.Unmarshal(env.Data, v)
}

// Flag reads a Proxmox boolean, which the API sends as 0/1 or true/false.
type Flag bool

func (f *Flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = Flag(s == "1" || s == "true")
	return nil
}

// Resource is one item of GET /cluster/resources (the fields Farranest uses).
type Resource struct {
	ID         string  `json:"id"`
	Type       string  `json:"type"` // node, qemu, lxc, storage, pool, sdn…
	Node       string  `json:"node"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	VMID       int     `json:"vmid"`
	CPU        float64 `json:"cpu"` // fraction of maxcpu
	MaxCPU     float64 `json:"maxcpu"`
	Mem        int64   `json:"mem"`
	MaxMem     int64   `json:"maxmem"`
	Disk       int64   `json:"disk"`
	MaxDisk    int64   `json:"maxdisk"`
	Uptime     int64   `json:"uptime"`
	Tags       string  `json:"tags"`
	Template   Flag    `json:"template"`
	Storage    string  `json:"storage"`
	PluginType string  `json:"plugintype"`
	Shared     Flag    `json:"shared"`
	Lock       string  `json:"lock"`
	HAState    string  `json:"hastate"`
	// RTime: when the guest was registered in this cluster, in ms (Proxmox
	// VE 9.3); 0 when the server does not send it.
	RTime int64 `json:"rtime"`
}

// Resources is the whole cluster in one request: nodes, guests and storage.
func (c *Client) Resources(ctx context.Context) ([]Resource, error) {
	var out []Resource
	err := c.get(ctx, "/cluster/resources", &out)
	return out, err
}

// Version is GET /version.
type Version struct {
	Release string `json:"release"`
	Version string `json:"version"`
}

func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.get(ctx, "/version", &v)
	return v, err
}

// Permissions is GET /access/permissions for the token itself: path →
// privilege → propagate. With no path, it is every path Proxmox knows of
// where the token has some privilege; with one, only that path, empty when
// it has none.
func (c *Client) Permissions(ctx context.Context, path string) (map[string]map[string]Flag, error) {
	q := "/access/permissions"
	if path != "" {
		q += "?path=" + url.QueryEscape(path)
	}
	var p map[string]map[string]Flag
	err := c.get(ctx, q, &p)
	return p, err
}

// Missing lists what the token lacks to see the whole cluster: VM.Audit on
// /vms, without which /cluster/resources leaves guests out (and a guest left
// out would look gone), and Sys.Audit on /nodes, without which the nodes come
// without CPU, memory and uptime. Both propagated. What the token has on / is
// not enough: a permission on /vms (NoAccess, say) replaces it. Proxmox
// always answers with /vms and /nodes, inherited privileges included, and
// leaves out a path without any.
func Missing(perms map[string]map[string]Flag) []string {
	var out []string
	for _, need := range [][2]string{{"Sys.Audit", "/nodes"}, {"VM.Audit", "/vms"}} {
		if !bool(perms[need[1]][need[0]]) {
			out = append(out, need[0])
		}
	}
	return out
}

// Excess lists the privileges that change something: every one Proxmox has
// that is not an «.Audit» privilege, but for StartPrivilege, which a person
// may add. PVEAuditor holds only .Audit ones.
func Excess(perms map[string]map[string]Flag) []string {
	seen := map[string]bool{}
	for _, privs := range perms {
		for p := range privs {
			if !strings.HasSuffix(p, ".Audit") && p != StartPrivilege {
				seen[p] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
