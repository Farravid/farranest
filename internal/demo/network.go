package demo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/network"
)

// Phase 4 demo: a home LAN on 192.168.1.0/24 as farranest-scanner would report it.
// Vendors are what the bundled OUI database returns for those prefixes.

type demoDevice struct {
	mac, ip, vendor    string
	random             bool
	mdns, netbios, dns string
	ageDays            int  // first seen this many days ago
	online             bool // answers in the live scans
	known, muted       bool
	group, name, notes string
	oldIP              string // an earlier address (IP history)
}

var lan = []demoDevice{
	{mac: "3c:a6:2f:41:8e:10", ip: "192.168.1.1", vendor: "AVM Audiovisuelles Marketing und Computersysteme GmbH", dns: "fritz.box", ageDays: 420, online: true, known: true, group: "Red", name: "Router"},
	{mac: "74:83:c2:1a:22:01", ip: "192.168.1.2", vendor: "Ubiquiti Inc", mdns: "u6-lite-livingroom.local", ageDays: 410, online: true, known: true, group: "Red"},
	{mac: "74:83:c2:1a:22:02", ip: "192.168.1.3", vendor: "Ubiquiti Inc", mdns: "usw-lite-8.local", ageDays: 410, online: true, known: true, group: "Red", name: "Switch del rack"},
	{mac: "9c:6b:00:31:5a:10", ip: "192.168.1.10", vendor: "ASRock Incorporation", mdns: "atlas.local", dns: "atlas.home.arpa", ageDays: 300, online: true, known: true, group: "Servidores", notes: "Host de Farranest"},
	{mac: "00:11:32:9a:bc:01", ip: "192.168.1.11", vendor: "Synology Incorporated", mdns: "nas.local", netbios: "NAS", ageDays: 400, online: true, known: true, group: "Servidores"},
	{mac: "d8:3a:dd:44:10:07", ip: "192.168.1.12", vendor: "Raspberry Pi Trading Ltd", mdns: "pi-dns.local", ageDays: 380, online: true, known: true, group: "Servidores", oldIP: "192.168.1.120"},
	{mac: "b8:27:eb:5c:21:9e", ip: "192.168.1.13", vendor: "Raspberry Pi Foundation", mdns: "pi-zigbee.local", ageDays: 370, online: true, known: true, group: "Domótica"},
	{mac: "04:42:1a:88:3d:20", ip: "192.168.1.20", vendor: "ASUSTek COMPUTER INC.", netbios: "TORRE", dns: "torre.home.arpa", ageDays: 360, online: false, known: true, group: "Ordenadores"},
	{mac: "a4:c3:f0:62:91:aa", ip: "192.168.1.21", vendor: "Intel Corporate", mdns: "portatil-sam.local", ageDays: 90, online: true, known: true, group: "Ordenadores", oldIP: "192.168.1.143"},
	{mac: "48:a6:b8:0e:71:30", ip: "192.168.1.30", vendor: "Sonos, Inc.", mdns: "Sonos-LivingRoom.local", ageDays: 330, online: true, known: true, group: "Multimedia", name: "Sonos salón"},
	{mac: "48:a6:b8:0e:71:31", ip: "192.168.1.31", vendor: "Sonos, Inc.", mdns: "Sonos-Cocina.local", ageDays: 330, online: true, known: true, group: "Multimedia", name: "Sonos cocina"},
	{mac: "00:17:88:7b:1c:40", ip: "192.168.1.40", vendor: "Signify Netherlands B.V.", mdns: "Philips-hue.local", ageDays: 390, online: true, known: true, group: "Domótica", name: "Puente Hue"},
	{mac: "e8:db:84:12:30:41", ip: "192.168.1.41", vendor: "Allterco Robotics EOOD", mdns: "shellyplug-s-1230.local", ageDays: 210, online: true, known: true, group: "Domótica", name: "Enchufe lavadora"},
	{mac: "e8:db:84:12:30:42", ip: "192.168.1.42", vendor: "Allterco Robotics EOOD", mdns: "shelly1pm-3042.local", ageDays: 210, online: true, known: true, group: "Domótica", name: "Luz pasillo"},
	{mac: "e8:db:84:12:30:43", ip: "192.168.1.43", vendor: "Allterco Robotics EOOD", mdns: "shellyplus2pm-3043.local", ageDays: 150, online: true, known: true, group: "Domótica", name: "Persiana dormitorio"},
	{mac: "24:0a:c4:aa:01:45", ip: "192.168.1.45", vendor: "Espressif Inc.", mdns: "sensor-livingroom.local", ageDays: 260, online: true, known: true, group: "Domótica"},
	{mac: "24:0a:c4:aa:01:46", ip: "192.168.1.46", vendor: "Espressif Inc.", mdns: "sensor-terraza.local", ageDays: 255, online: true, known: true, group: "Domótica"},
	{mac: "a4:cf:12:3b:77:47", ip: "192.168.1.47", vendor: "Espressif Inc.", mdns: "nspanel-cocina.local", ageDays: 120, online: true, known: true, group: "Domótica"},
	{mac: "a4:cf:12:3b:77:48", ip: "192.168.1.48", vendor: "Espressif Inc.", ageDays: 95, online: true, known: true, group: "Domótica", name: "Medidor de consumo"},
	{mac: "64:cb:e9:5d:02:50", ip: "192.168.1.50", vendor: "LG Innotek", dns: "lgwebostv.home.arpa", ageDays: 340, online: true, known: true, group: "Multimedia", name: "Tele del salón"},
	{mac: "f4:f5:d8:6e:90:51", ip: "192.168.1.51", vendor: "Google, Inc.", mdns: "Chromecast-Dormitorio.local", ageDays: 300, online: false, known: true, group: "Multimedia"},
	{mac: "00:80:77:c1:22:60", ip: "192.168.1.60", vendor: "Brother Industries, LTD.", mdns: "BRW008077C12260.local", netbios: "BRW008077C12260", ageDays: 400, online: true, known: true, group: "Oficina", name: "Impresora"},
	{mac: "b0:4a:39:20:5e:70", ip: "192.168.1.70", vendor: "Beijing Roborock Technology Co., Ltd.", ageDays: 180, online: true, known: true, group: "Domótica", name: "Robot aspirador"},
	{mac: "ec:71:db:0a:b2:80", ip: "192.168.1.80", vendor: "Reolink Innovation Limited", mdns: "reolink-puerta.local", ageDays: 160, online: true, known: true, group: "Seguridad", name: "Timbre"},
	{mac: "98:b6:e9:34:51:90", ip: "192.168.1.90", vendor: "Nintendo Co.,Ltd", ageDays: 230, online: false, known: true, group: "Multimedia", name: "Switch"},
	{mac: "f0:18:98:7a:44:91", ip: "192.168.1.91", vendor: "Apple, Inc.", mdns: "iPad-de-Sam.local", ageDays: 280, online: true, known: true, group: "Móviles"},
	{mac: "2a:1f:5c:90:6e:01", ip: "192.168.1.101", random: true, mdns: "iPhone-de-Sam.local", ageDays: 200, online: true, known: true, group: "Móviles"},
	{mac: "da:7e:31:02:c8:02", ip: "192.168.1.102", random: true, dns: "galaxy-s24.home.arpa", ageDays: 140, online: true, known: true, group: "Móviles", name: "Móvil de Alex"},
	{mac: "ee:42:9b:57:10:03", ip: "192.168.1.103", random: true, mdns: "iPhone.local", ageDays: 60, online: false, known: true, group: "Móviles", name: "Móvil de Robin"},
	{mac: "6e:2d:a0:13:f7:04", ip: "192.168.1.104", random: true, ageDays: 25, online: true, known: true, group: "Móviles", name: "Reloj"},
	{mac: "d4:a6:51:33:09:a1", ip: "192.168.1.161", vendor: "Tuya Smart Inc.", ageDays: 3, online: true, known: false, notes: ""},
	{mac: "5a:9c:21:e0:44:b2", ip: "192.168.1.178", random: true, dns: "pixel-8.home.arpa", ageDays: 5, online: false, known: false, muted: true, notes: "Móvil de visita; avisos silenciados"},
	{mac: "a0:20:a6:11:2c:93", ip: "192.168.1.93", vendor: "Espressif Inc.", mdns: "esp-pecera.local", ageDays: 45, online: true, known: true, group: "Domótica", name: "Pecera"},
	{mac: "28:6c:07:0b:3a:94", ip: "192.168.1.94", vendor: "XIAOMI Electronics,CO.,LTD", ageDays: 70, online: true, known: true, group: "Domótica", name: "Purificador"},
}

// The newcomer appears in a scan about two minutes after Farranest starts.
var newcomer = demoDevice{mac: "34:85:18:7f:21:0c", ip: "192.168.1.187", vendor: "Espressif Inc.", mdns: "esp32c3-7f21.local"}

const demoSeq = 100

// RunNetwork seeds the LAN history once and keeps «scanning» every minute.
func RunNetwork(ctx context.Context, svc *network.Service) {
	start := time.Now()
	seedLAN(ctx, svc.DB, start)
	svc.SetDemoStatus("0.4.0-demo", []agentproto.Interface{{Name: "enp5s0", CIDR: "192.168.1.10/24", MAC: "9c:6b:00:31:5a:10"}}, []string{"192.168.1.0/24"})
	scan := func() {
		at := time.Now()
		res := agentproto.ScanResult{StartedAt: at.Add(-6 * time.Second).UnixMilli(), EndedAt: at.UnixMilli(), Subnets: []string{"192.168.1.0/24"},
			Interfaces: []agentproto.Interface{{Name: "enp5s0", CIDR: "192.168.1.10/24", MAC: "9c:6b:00:31:5a:10"}}, Errors: []string{}}
		list := lan
		if time.Since(start) > 2*time.Minute {
			list = append(append([]demoDevice{}, lan...), newcomer)
		}
		for i, d := range list {
			if !d.online && d.mac != newcomer.mac {
				continue
			}
			rtt := 0.6 + float64(i%7)*0.9
			sd := agentproto.ScanDevice{MAC: d.mac, IP: d.ip, Vendor: d.vendor, Random: d.random, RTTMs: &rtt, Via: []string{"arp"}}
			sd.Names.MDNS, sd.Names.NetBIOS, sd.Names.DNS = d.mdns, d.netbios, d.dns
			if d.mdns != "" {
				sd.Via = append(sd.Via, "mdns")
			}
			if d.netbios != "" {
				sd.Via = append(sd.Via, "netbios")
			}
			res.Devices = append(res.Devices, sd)
		}
		svc.Ingest(ctx, res)
	}
	svc.DemoScan = scan
	go func() {
		scan()
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				scan()
			}
		}
	}()
}

// seedLAN writes months of history into an empty inventory and marks the
// baseline as done, as if farranest-scanner had been running all along.
func seedLAN(ctx context.Context, db *sql.DB, now time.Time) {
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM devices`).Scan(&n)
	if n > 0 {
		return
	}
	day := 24 * time.Hour
	for i, d := range lan {
		first := now.Add(-time.Duration(d.ageDays) * day).Add(-time.Duration(i) * time.Hour)
		last := now.Add(-time.Minute)
		lastScan := demoSeq
		if !d.online {
			last = now.Add(-time.Duration(3+i%5) * time.Hour)
			lastScan = demoSeq - 20
		}
		var alerted any
		if !d.known {
			alerted = first.UnixMilli()
		}
		via := []string{"arp"}
		if d.mdns != "" {
			via = append(via, "mdns")
		}
		vb, _ := json.Marshal(via)
		db.ExecContext(ctx, `INSERT INTO devices(mac,ip,vendor,random,mdns,netbios,dns,name,notes,grp,known,muted,first_seen,last_seen,last_scan,via,alerted_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.mac, d.ip, d.vendor, d.random, d.mdns, d.netbios, d.dns, d.name, d.notes, d.group,
			d.known, d.muted, first.UnixMilli(), last.UnixMilli(), lastScan, string(vb), alerted)
		if d.oldIP != "" {
			mid := first.Add(now.Sub(first) / 2)
			db.ExecContext(ctx, `INSERT INTO device_ips(mac,ip,first_seen,last_seen) VALUES(?,?,?,?)`, d.mac, d.oldIP, first.UnixMilli(), mid.UnixMilli())
			db.ExecContext(ctx, `INSERT INTO device_ips(mac,ip,first_seen,last_seen) VALUES(?,?,?,?)`, d.mac, d.ip, mid.UnixMilli(), last.UnixMilli())
		} else {
			db.ExecContext(ctx, `INSERT INTO device_ips(mac,ip,first_seen,last_seen) VALUES(?,?,?,?)`, d.mac, d.ip, first.UnixMilli(), last.UnixMilli())
		}
	}
	put := func(k string, v any) {
		b, _ := json.Marshal(v)
		db.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, string(b))
	}
	put("network_scan_seq", demoSeq)
	put("network_baseline_done", true)
	// The Tuya plug appeared three days ago and is still waiting for an answer.
	for _, d := range lan {
		if !d.known && !d.muted {
			db.ExecContext(ctx, `INSERT INTO review_items(kind,resource,resource_id,title,summary,created_at,undo) VALUES('approval','device',?,?,?,?,?)`,
				d.mac, "¿Es tuyo? "+d.mac, fmt.Sprintf("Apareció en la red con la IP %s (%s). Apruébalo si lo reconoces; si no, sigue marcado como desconocido.", d.ip, d.vendor),
				now.Add(-time.Duration(d.ageDays)*day).UnixMilli(), `{"kind":"device","data":{"mac":"`+d.mac+`"}}`)
		}
	}
}
