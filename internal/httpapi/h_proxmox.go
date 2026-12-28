package httpapi

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/settings"
)

func (s *Server) proxmoxRoutes() []Route {
	return []Route{
		r("GET", "/proxmox", "Proxmox", "proxmoxInventory", "Proxmox VE nodes, VMs, containers and storage as last read, with each monitor's state", "read").with(s.proxmoxGet).io("", "Proxmox"),
		r("PUT", "/proxmox/settings", "Proxmox", "proxmoxSettingsPut", "Saves the Proxmox VE connection (a read-only API token)", "admin").person().with(s.proxmoxSettingsPut).io("ProxmoxSettings", "Settings"),
		r("POST", "/proxmox/test", "Proxmox", "proxmoxTest", "Tries a Proxmox VE connection without saving it", "admin").person().with(s.proxmoxTest).io("ProxmoxSettings", "ProxmoxTest"),
		r("PUT", "/proxmox/guests/{kind}/{vmid}/power", "Proxmox", "proxmoxGuestPower", "Marks a VM or container as always on, or as stopped now and then (stopped is off, not down)", "admin").with(s.proxmoxPower).io("Object", "Object"),
		r("POST", "/proxmox/guests/{kind}/{vmid}/start", "Proxmox", "proxmoxGuestStart", "Starts a stopped VM or container that must always run, if the token was given VM.PowerMgmt", "restart").acts().with(s.proxmoxStart).remediation().io("", "Object"),
	}
}

func publicProxmox(p settings.Proxmox) map[string]any {
	return map[string]any{"enabled": p.Enabled, "url": p.URL, "tokenId": p.TokenID, "hasSecret": p.Secret != "", "fingerprint": p.Fingerprint, "ca": p.CA}
}

func (s *Server) proxmoxGet(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "guests.reason") // the monitor's last message
	writeJSON(w, 200, s.Proxmox.View(r.Context()))
}

type proxmoxInput struct {
	Enabled     bool    `json:"enabled"`
	URL         string  `json:"url"`
	TokenID     string  `json:"tokenId"`
	Secret      *string `json:"secret"` // nil keeps the saved one, "" clears it
	Fingerprint string  `json:"fingerprint"`
	CA          string  `json:"ca"`
}

// proxmoxConf checks the input against the saved connection and returns the
// configuration (secret still sealed) and the secret in clear.
func (s *Server) proxmoxConf(in proxmoxInput, cur settings.Proxmox) (settings.Proxmox, string, error) {
	next := settings.Proxmox{Enabled: in.Enabled, URL: strings.TrimRight(strings.TrimSpace(in.URL), "/"), TokenID: strings.TrimSpace(in.TokenID),
		Fingerprint: strings.TrimSpace(in.Fingerprint), CA: strings.TrimSpace(in.CA), Secret: cur.Secret}
	if next.URL != "" {
		u, err := url.Parse(next.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return next, "", &fieldErr{"invalid_url", "The address must start with https:// (Proxmox listens on https://host:8006)"}
		}
	}
	if next.TokenID != "" && !proxmox.ValidTokenID(next.TokenID) {
		return next, "", &fieldErr{"invalid_token_id", "The token ID looks like user@realm!name, for example farranest@pve!monitor"}
	}
	if next.Fingerprint != "" {
		fp, ok := proxmox.NormFingerprint(next.Fingerprint)
		if !ok {
			return next, "", &fieldErr{"invalid_fingerprint", "The fingerprint is the certificate's SHA-256: 32 pairs of hex digits, as Proxmox shows it"}
		}
		next.Fingerprint = colons(fp)
	}
	if next.CA != "" {
		if b, _ := pem.Decode([]byte(next.CA)); b == nil {
			return next, "", &fieldErr{"invalid_ca", "The CA must be a PEM certificate (-----BEGIN CERTIFICATE-----)"}
		} else if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			return next, "", &fieldErr{"invalid_ca", "The CA must be a PEM certificate (-----BEGIN CERTIFICATE-----)"}
		}
	}
	if err := keepSecret(cur.Secret, in.Secret, cur.URL, next.URL, "Proxmox", "the token secret"); err != nil {
		return next, "", err
	}
	if in.TokenID != "" && cur.TokenID != "" && next.TokenID != cur.TokenID && in.Secret == nil {
		return next, "", &fieldErr{"secret_needed", "You changed the token ID: enter its secret too"}
	}
	plain := s.Settings.Reveal(settings.FieldProxmoxSecret, cur.Secret)
	if in.Secret != nil {
		plain = strings.TrimSpace(*in.Secret)
		if err := s.sealInto(settings.FieldProxmoxSecret, &next.Secret, &plain); err != nil {
			return next, "", err
		}
		if plain == "" {
			next.Secret = ""
		}
	}
	if next.Enabled && (next.URL == "" || next.TokenID == "" || next.Secret == "") {
		return next, "", &fieldErr{"incomplete", "To turn it on, fill in the address, the token ID and its secret"}
	}
	return next, plain, nil
}

func colons(hexfp string) string {
	parts := make([]string, 0, len(hexfp)/2)
	for i := 0; i+1 < len(hexfp); i += 2 {
		parts = append(parts, strings.ToUpper(hexfp[i:i+2]))
	}
	return strings.Join(parts, ":")
}

func (s *Server) proxmoxSettingsPut(w http.ResponseWriter, r *http.Request, c *req) {
	var in proxmoxInput
	if !decode(w, r, &in) {
		return
	}
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
		next, _, err := s.proxmoxConf(in, a.Proxmox)
		if err != nil {
			return err
		}
		a.Proxmox = next
		return nil
	})
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.proxmox", "settings:proxmox", "Proxmox VE connection: changes saved", audit.NewUndo("settings.restore", prev))
	s.Proxmox.Trigger()
	s.Hub.Publish("settings", map[string]string{"section": "proxmox"})
	writeJSON(w, 200, publicSettings(s.Settings.Get()))
}

func (s *Server) proxmoxTest(w http.ResponseWriter, r *http.Request, c *req) {
	var in proxmoxInput
	if !decode(w, r, &in) {
		return
	}
	in.Enabled = true
	conf, secret, err := s.proxmoxConf(in, s.Settings.Get().Proxmox)
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, s.Proxmox.Test(r.Context(), conf, secret))
}

func (s *Server) proxmoxStart(w http.ResponseWriter, r *http.Request, c *req) {
	kind := r.PathValue("kind")
	vmid, ok := handsoff.ID(r.PathValue("vmid"))
	if (kind != "qemu" && kind != "lxc") || !ok {
		writeErr(w, 404, "not_found", "No such guest")
		return
	}
	ref := kind + "/" + strconv.FormatInt(vmid, 10)
	name, err := s.Proxmox.StartGuest(r.Context(), ref)
	var no *proxmox.StartRefused
	switch {
	case errors.Is(err, proxmox.ErrCannotStart):
		writeErr(w, 409, "read_only_token", err.Error())
		return
	case errors.As(err, &no):
		writeErr(w, 409, "not_startable", no.Msg)
		return
	case err != nil:
		writeErr(w, 502, "proxmox", proxmox.Explain(err))
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "proxmox.start", "proxmox:"+ref, fmt.Sprintf("Proxmox guest “%s” started", name), nil)
	writeJSON(w, 200, map[string]string{"ref": ref, "name": name})
}

func (s *Server) proxmoxPower(w http.ResponseWriter, r *http.Request, c *req) {
	kind := r.PathValue("kind")
	vmid, ok := handsoff.ID(r.PathValue("vmid"))
	if (kind != "qemu" && kind != "lxc") || !ok {
		writeErr(w, 404, "not_found", "No such guest")
		return
	}
	var in struct {
		Power string `json:"power"`
	}
	if !decode(w, r, &in) {
		return
	}
	ref := kind + "/" + strconv.FormatInt(vmid, 10)
	was, _ := s.Proxmox.SavedPower(r.Context(), ref)
	prev, err := s.Proxmox.SetPower(r.Context(), ref, in.Power)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "not_found", "No such guest")
		return
	case err != nil && err.Error() == "invalid_power":
		writeErr(w, 400, "invalid_power", "Power is always or intermittent")
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	msg := fmt.Sprintf("Proxmox %s: must always run", ref)
	if in.Power == "intermittent" {
		msg = fmt.Sprintf("Proxmox %s: stopped now and then", ref)
	}
	s.Audit.Record(r.Context(), c.actor(), "proxmox.power", "proxmox:"+ref, msg, audit.NewUndo("proxmox.power", was))
	writeJSON(w, 200, map[string]string{"ref": ref, "power": in.Power, "previous": prev})
}

func (s *Server) proxmoxPowerBack(ctx context.Context, data json.RawMessage) *audit.Undo {
	var d proxmox.PowerWas
	json.Unmarshal(data, &d)
	if s.Proxmox == nil {
		return nil
	}
	now, err := s.Proxmox.SavedPower(ctx, d.Ref)
	if err != nil {
		return nil
	}
	return audit.NewUndo("proxmox.power", now)
}

func (s *Server) restoreProxmoxPower(ctx context.Context, data json.RawMessage) error {
	var d proxmox.PowerWas
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	if s.Proxmox == nil {
		return errors.New("Proxmox is not available in this installation")
	}
	return s.Proxmox.RestorePower(ctx, d)
}
