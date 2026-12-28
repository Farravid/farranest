package demo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/network"
)

// Phase 4 demo: a home LAN on 192.0.2.0/24 as farranest-scanner would report it.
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
	watch              bool   // alerts when it goes away and comes back
	commutes           bool   // leaves in the morning and comes back in the evening
}

var lan = []demoDevice{
	{mac: "3c:a6:2f:41:8e:10", ip: "192.0.2.1", vendor: "AVM Audiovisuelles Marketing und Computersysteme GmbH", dns: "fritz.box", ageDays: 420, online: true, known: true, group: catalog.Network, name: "Router"},
	{mac: "74:83:c2:1a:22:01", ip: "192.0.2.2", vendor: "Ubiquiti Inc", mdns: "u6-lite-living-room.local", ageDays: 410, online: true, known: true, group: catalog.Network},
	{mac: "74:83:c2:1a:22:02", ip: "192.0.2.3", vendor: "Ubiquiti Inc", mdns: "usw-lite-8.local", ageDays: 410, online: true, known: true, group: catalog.Network, name: "Rack switch"},
	{mac: "9c:6b:00:31:5a:10", ip: "192.0.2.10", vendor: "ASRock Incorporation", mdns: "atlas.local", dns: "atlas.home.arpa", ageDays: 300, online: true, known: true, group: "Servers", notes: "Farranest host"},
	{mac: "00:11:32:9a:bc:01", ip: "192.0.2.11", vendor: "Synology Incorporated", mdns: "nas.local", netbios: "NAS", ageDays: 400, online: true, known: true, group: "Servers"},
	{mac: "d8:3a:dd:44:10:07", ip: "192.0.2.12", vendor: "Raspberry Pi Trading Ltd", mdns: "pi-dns.local", ageDays: 380, online: true, known: true, group: "Servers", oldIP: "192.0.2.120"},
	{mac: "b8:27:eb:5c:21:9e", ip: "192.0.2.13", vendor: "Raspberry Pi Foundation", mdns: "pi-zigbee.local", ageDays: 370, online: true, known: true, group: catalog.Home},
	{mac: "04:42:1a:88:3d:20", ip: "192.0.2.20", vendor: "ASUSTek COMPUTER INC.", netbios: "TOWER", dns: "tower.home.arpa", ageDays: 360, online: false, known: true, group: "Computers", watch: true},
	{mac: "a4:c3:f0:62:91:aa", ip: "192.0.2.21", vendor: "Intel Corporate", mdns: "sam-laptop.local", ageDays: 90, online: true, known: true, group: "Computers", oldIP: "192.0.2.143", commutes: true, watch: true},
	{mac: "d8:bb:c1:47:0e:22", ip: "192.0.2.22", vendor: "Micro-Star INTL CO., LTD.", mdns: "", dns: "study.home.arpa", ageDays: 120, online: false, known: true, group: "Computers"},
	{mac: "48:a6:b8:0e:71:30", ip: "192.0.2.30", vendor: "Sonos, Inc.", mdns: "Sonos-Living-Room.local", ageDays: 330, online: true, known: true, group: catalog.Media, name: "Living room Sonos"},
	{mac: "48:a6:b8:0e:71:31", ip: "192.0.2.31", vendor: "Sonos, Inc.", mdns: "Sonos-Kitchen.local", ageDays: 330, online: true, known: true, group: catalog.Media, name: "Kitchen Sonos"},
	{mac: "00:17:88:7b:1c:40", ip: "192.0.2.40", vendor: "Signify Netherlands B.V.", mdns: "Philips-hue.local", ageDays: 390, online: true, known: true, group: catalog.Home, name: "Hue bridge"},
	{mac: "e8:db:84:12:30:41", ip: "192.0.2.41", vendor: "Allterco Robotics EOOD", mdns: "shellyplug-s-1230.local", ageDays: 210, online: true, known: true, group: catalog.Home, name: "Washing machine plug"},
	{mac: "e8:db:84:12:30:42", ip: "192.0.2.42", vendor: "Allterco Robotics EOOD", mdns: "shelly1pm-3042.local", ageDays: 210, online: true, known: true, group: catalog.Home, name: "Hallway light"},
	{mac: "e8:db:84:12:30:43", ip: "192.0.2.43", vendor: "Allterco Robotics EOOD", mdns: "shellyplus2pm-3043.local", ageDays: 150, online: true, known: true, group: catalog.Home, name: "Bedroom blind"},
	{mac: "24:0a:c4:aa:01:45", ip: "192.0.2.45", vendor: "Espressif Inc.", mdns: "sensor-living-room.local", ageDays: 260, online: true, known: true, group: catalog.Home},
	{mac: "24:0a:c4:aa:01:46", ip: "192.0.2.46", vendor: "Espressif Inc.", mdns: "sensor-terrace.local", ageDays: 255, online: true, known: true, group: catalog.Home},
	{mac: "a4:cf:12:3b:77:47", ip: "192.0.2.47", vendor: "Espressif Inc.", mdns: "nspanel-kitchen.local", ageDays: 120, online: true, known: true, group: catalog.Home},
	{mac: "a4:cf:12:3b:77:48", ip: "192.0.2.48", vendor: "Espressif Inc.", ageDays: 95, online: true, known: true, group: catalog.Home, name: "Power meter"},
	{mac: "64:cb:e9:5d:02:50", ip: "192.0.2.50", vendor: "LG Innotek", dns: "lgwebostv.home.arpa", ageDays: 340, online: true, known: true, group: catalog.Media, name: "Living room TV"},
	{mac: "f4:f5:d8:6e:90:51", ip: "192.0.2.51", vendor: "Google, Inc.", mdns: "Chromecast-Bedroom.local", ageDays: 300, online: false, known: true, group: catalog.Media},
	{mac: "00:80:77:c1:22:60", ip: "192.0.2.60", vendor: "Brother Industries, LTD.", mdns: "BRW008077C12260.local", netbios: "BRW008077C12260", ageDays: 400, online: true, known: true, group: "Office", name: "Printer"},
	{mac: "b0:4a:39:20:5e:70", ip: "192.0.2.70", vendor: "Beijing Roborock Technology Co., Ltd.", ageDays: 180, online: true, known: true, group: catalog.Home, name: "Robot vacuum"},
	{mac: "ec:71:db:0a:b2:80", ip: "192.0.2.80", vendor: "Reolink Innovation Limited", mdns: "reolink-door.local", ageDays: 160, online: true, known: true, group: catalog.Security, name: "Doorbell"},
	{mac: "98:b6:e9:34:51:90", ip: "192.0.2.90", vendor: "Nintendo Co.,Ltd", ageDays: 230, online: false, known: true, group: catalog.Media, name: "Switch"},
	{mac: "f0:18:98:7a:44:91", ip: "192.0.2.91", vendor: "Apple, Inc.", mdns: "Sams-iPad.local", ageDays: 280, online: true, known: true, group: "Phones"},
	{mac: "2a:1f:5c:90:6e:01", ip: "192.0.2.101", random: true, mdns: "Sams-iPhone.local", ageDays: 200, online: true, known: true, group: "Phones", commutes: true},
	{mac: "da:7e:31:02:c8:02", ip: "192.0.2.102", random: true, dns: "galaxy-s24.home.arpa", ageDays: 140, online: true, known: true, group: "Phones", name: "Alex's phone", commutes: true},
	{mac: "ee:42:9b:57:10:03", ip: "192.0.2.103", random: true, mdns: "iPhone.local", ageDays: 60, online: false, known: true, group: "Phones", name: "Robin's phone", commutes: true},
	{mac: "6e:2d:a0:13:f7:04", ip: "192.0.2.104", random: true, ageDays: 25, online: true, known: true, group: "Phones", name: "Watch"},
	{mac: "d4:a6:51:33:09:a1", ip: "192.0.2.161", vendor: "Tuya Smart Inc.", ageDays: 3, online: true, known: false, notes: ""},
	{mac: "5a:9c:21:e0:44:b2", ip: "192.0.2.178", random: true, dns: "pixel-8.home.arpa", ageDays: 5, online: false, known: false, muted: true, notes: "Guest phone; alerts muted"},
	{mac: "a0:20:a6:11:2c:93", ip: "192.0.2.93", vendor: "Espressif Inc.", mdns: "esp-aquarium.local", ageDays: 45, online: true, known: true, group: catalog.Home, name: "Aquarium"},
	{mac: "28:6c:07:0b:3a:94", ip: "192.0.2.94", vendor: "XIAOMI Electronics,CO.,LTD", ageDays: 70, online: true, known: true, group: catalog.Home, name: "Air purifier"},
}

// The newcomer appears in a scan about two minutes after Farranest starts.
var newcomer = demoDevice{mac: "34:85:18:7f:21:0c", ip: "192.0.2.187", vendor: "Espressif Inc.", mdns: "esp32c3-7f21.local"}

const demoSeq = 100

// RunNetwork seeds the LAN history once and keeps "scanning" every minute.
func RunNetwork(ctx context.Context, svc *network.Service) {
	start := time.Now()
	seedLAN(ctx, svc.DB, start)
	svc.SetDemoStatus("0.4.0-demo", []agentproto.Interface{{Name: "enp5s0", CIDR: "192.0.2.10/24", MAC: "9c:6b:00:31:5a:10"}}, []string{"192.0.2.0/24"})
	scan := func() {
		at := time.Now()
		res := agentproto.ScanResult{StartedAt: at.Add(-6 * time.Second).UnixMilli(), EndedAt: at.UnixMilli(), Subnets: []string{"192.0.2.0/24"},
			Interfaces: []agentproto.Interface{{Name: "enp5s0", CIDR: "192.0.2.10/24", MAC: "9c:6b:00:31:5a:10"}}, Errors: []string{}}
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
		var alerted, awaySince any
		if !d.known {
			alerted = first.UnixMilli()
		}
		if !d.online {
			awaySince = last.UnixMilli()
		}
		via := []string{"arp"}
		if d.mdns != "" {
			via = append(via, "mdns")
		}
		vb, _ := json.Marshal(via)
		// A watched device that is already away was announced when it left.
		db.ExecContext(ctx, `INSERT INTO devices(mac,ip,vendor,random,mdns,netbios,dns,name,notes,grp,known,muted,first_seen,last_seen,last_scan,via,alerted_at,watch,away_since,away_alerted)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.mac, d.ip, d.vendor, d.random, d.mdns, d.netbios, d.dns, d.name, d.notes, d.group,
			d.known, d.muted, first.UnixMilli(), last.UnixMilli(), lastScan, string(vb), alerted, d.watch, awaySince, d.watch && !d.online)
		seedPresence(ctx, db, d, i, first, last, now)
		if d.oldIP != "" {
			mid := first.Add(now.Sub(first) / 2)
			db.ExecContext(ctx, `INSERT INTO device_events(mac,at,kind,ip,prev_ip) VALUES(?,?,'ip',?,?)`, d.mac, mid.UnixMilli(), d.ip, d.oldIP)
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
				d.mac, "Is this yours? "+d.mac, fmt.Sprintf("It showed up on the network with IP %s (%s). Approve it if you recognise it; otherwise it stays marked as unknown.", d.ip, d.vendor),
				now.Add(-time.Duration(d.ageDays)*day).UnixMilli(), `{"kind":"device","data":{"mac":"`+d.mac+`"}}`)
		}
	}
}

// seedPresence writes a month of the presence timeline: devices that commute
// leave on weekday mornings and come back in the evening, a few others drop
// off for a while, and an offline device ends away since it was last seen.
func seedPresence(ctx context.Context, db *sql.DB, d demoDevice, i int, first, last, now time.Time) {
	state := "back"
	ev := func(at time.Time, kind string) {
		state = kind
		db.ExecContext(ctx, `INSERT INTO device_events(mac,at,kind,ip) VALUES(?,?,?,?)`, d.mac, at.UnixMilli(), kind, d.ip)
	}
	pair := func(away, back time.Time) {
		if away.After(first) && back.Before(last.Add(-10*time.Minute)) {
			ev(away, "away")
			ev(back, "back")
		}
	}
	today := now.UTC().Truncate(24 * time.Hour)
	for day := 30; day >= 0; day-- {
		start := today.AddDate(0, 0, -day)
		switch {
		case d.commutes:
			if wd := start.Weekday(); wd == time.Saturday || wd == time.Sunday {
				if day%3 == i%3 { // an afternoon out at the weekend
					pair(start.Add(15*time.Hour+time.Duration(i%5*9)*time.Minute), start.Add(19*time.Hour+time.Duration(i%5*13)*time.Minute))
				}
				continue
			}
			pair(start.Add(7*time.Hour+time.Duration(i%5*9)*time.Minute), start.Add(17*time.Hour+time.Duration(i%5*11+day%3*17)*time.Minute))
		case d.group == "Computers" || d.group == catalog.Media && !d.online:
			// Off most of the time, switched on some evenings.
			if day == 30 {
				ev(start, "away")
			}
			if on, off := start.Add(18*time.Hour+time.Duration(i%5*7)*time.Minute), start.Add(23*time.Hour); day%2 == i%2 && off.Before(last) {
				ev(on, "back")
				ev(off, "away")
			}
		case day == 9+i%11 && i%4 == 0:
			// A short drop: a power cut on the socket, a Wi-Fi hiccup.
			pair(start.Add(13*time.Hour), start.Add(13*time.Hour+time.Duration(35+i)*time.Minute))
		}
	}
	if !d.online {
		if state == "away" { // it was on for a while before it was last seen
			ev(last.Add(-90*time.Minute), "back")
		}
		ev(last, "away")
	}
}
