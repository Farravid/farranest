// Command farranest-scanner sweeps the LAN and reports to Farranest over the local
// socket (ARCHITECTURE.md, «Network scanner»).
//
//	farranest-scanner                                  run (connects to FARRANEST_SCANNER_SOCKET)
//	farranest-scanner once [--subnet CIDR]... [--json] one sweep printed here, for diagnosing
//	farranest-scanner version
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/scanner"
)

var version = "0.4.0-dev"

func main() {
	args := os.Args[1:]
	cmd := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "run":
		log := slog.New(slog.NewTextHandler(os.Stderr, nil))
		s := &scanner.Scanner{Socket: os.Getenv("FARRANEST_SCANNER_SOCKET"), Version: version, Log: log}
		log.Info("farranest-scanner", "version", version)
		s.Run(ctx)
	case "once":
		os.Exit(once(ctx, args))
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "orden desconocida %q: run, once o version\n", cmd)
		os.Exit(2)
	}
}

type subnets []string

func (s *subnets) String() string     { return strings.Join(*s, ",") }
func (s *subnets) Set(v string) error { *s = append(*s, v); return nil }

func once(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("once", flag.ContinueOnError)
	var nets subnets
	fs.Var(&nets, "subnet", "subred a barrer (se puede repetir); por defecto, las de este equipo")
	asJSON := fs.Bool("json", false, "salida en JSON")
	dns := fs.String("dns", "", "servidor DNS para los nombres inversos")
	timeout := fs.Duration("timeout", time.Second, "espera por equipo")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	res := scanner.Scan(ctx, agentproto.ScanConfig{Subnets: nets, DNSServer: *dns, PingTimeoutMs: int(timeout.Milliseconds())})
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		e.Encode(res)
		return 0
	}
	fmt.Printf("Subredes: %s · %d dispositivos · %.1f s\n", strings.Join(res.Subnets, ", "), len(res.Devices), float64(res.EndedAt-res.StartedAt)/1000)
	for _, d := range res.Devices {
		name := d.Names.MDNS
		if name == "" {
			name = d.Names.NetBIOS
		}
		if name == "" {
			name = d.Names.DNS
		}
		vendor := d.Vendor
		if d.Random {
			vendor = "MAC aleatoria"
		}
		fmt.Printf("  %-15s  %s  %-28.28s  %-24.24s  %s\n", d.IP, d.MAC, vendor, name, strings.Join(d.Via, ","))
	}
	for _, e := range res.Errors {
		fmt.Fprintln(os.Stderr, "aviso:", e)
	}
	return 0
}
