// Command farranest-agent measures one machine and reports to
// the Farranest hub over an authenticated, encrypted channel. It only answers a
// closed set of commands; it cannot run programs on request.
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

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
)

var version = "0.2.0-dev"

func main() {
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", agent.DefaultPath(), "path to agent.yml")
	fs.Parse(args)

	switch cmd {
	case "version":
		fmt.Println(version)
		return
	case "install", "uninstall":
		// The Windows service (install.ps1 runs it).
		if err := service(cmd); err != nil {
			fmt.Fprintln(os.Stderr, "farranest-agent:", err)
			os.Exit(1)
		}
		return
	case "app-data":
		// Run by the agent itself as root, in a one-off unit (snapshot.go).
		if err := agent.AppData(fs.Args(), os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "smart":
		// What the agent would send about the disks, to check the permissions
		// of install.sh --smart: systemd-run -p User=farranest-agent … farranest-agent smart
		s := agent.NewSmart()
		if s == nil {
			fmt.Fprintln(os.Stderr, "farranest-agent: SMART is Linux only")
			os.Exit(1)
		}
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		e.Encode(s.Collect(context.Background()))
		return
	case "jobs", "packages":
		// What the agent would send about backups, automatic updates and
		// packages, to check what it can read: systemd-run -p User=farranest-agent … farranest-agent jobs
		var out any
		if cmd == "jobs" {
			cfg, err := agent.LoadConfig(*cfgPath)
			if err != nil {
				fmt.Fprintln(os.Stderr, "farranest-agent:", err)
				os.Exit(1)
			}
			if j := agent.NewJobs(cfg); j != nil {
				out = j.Collect(context.Background())
			}
		} else if p := agent.NewPackages(); p != nil {
			out = p.Collect(context.Background())
		}
		if out == nil {
			fmt.Fprintln(os.Stderr, "farranest-agent: Linux only (packages: apt only)")
			os.Exit(1)
		}
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		e.Encode(out)
		return
	case "tasks":
		// Farranest's tasks without a hub, or to test: farranest-agent tasks list,
		// farranest-agent tasks apply tasks.json (a TasksApplyArgs: the whole set).
		if err := tasksCmd(*cfgPath, fs.Args()); err != nil {
			fmt.Fprintln(os.Stderr, "farranest-agent:", err)
			os.Exit(1)
		}
		return
	case "restic":
		// Read a restic repository as Farranest does, without a hub: farranest-agent
		// restic snapshots|stats|ls|check|restore|init ARGS.json (a ResticArgs).
		if err := resticCmd(*cfgPath, fs.Args()); err != nil {
			fmt.Fprintln(os.Stderr, "farranest-agent:", err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewTextHandler(logOutput(), nil))
	cfg, err := agent.LoadConfig(*cfgPath)
	if err != nil {
		log.Error("could not read the configuration", "err", err)
		os.Exit(1)
	}
	st, err := agent.LoadState(cfg.StateDir)
	if err != nil {
		log.Error("could not read the identity", "err", err)
		os.Exit(1)
	}
	switch cmd {
	case "fingerprint":
		fmt.Println(st.Fingerprint())
	case "polkit":
		fmt.Print(agent.PolkitRules(cfg, "farranest-agent"))
	case "run":
		a := agent.New(cfg, st, log, version)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		log.Info("farranest-agent", "version", version, "fingerprint", st.Fingerprint())
		if isService() {
			if err := runService(a); err != nil {
				log.Error("the service stopped", "err", err)
				os.Exit(1)
			}
			return
		}
		a.Run(ctx)
	default:
		fmt.Fprintln(os.Stderr, "usage: farranest-agent [run|fingerprint|polkit|smart|jobs|packages|tasks|restic|install|uninstall|version] [-config PATH]")
		os.Exit(2)
	}
}

func tasksCmd(cfgPath string, args []string) error {
	cfg, err := agent.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	t := agent.NewTasks(cfg)
	if t == nil {
		return fmt.Errorf("Farranest tasks only exist on Linux")
	}
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	switch {
	case len(args) == 1 && args[0] == "list":
		list, err := t.List()
		if err != nil {
			return err
		}
		return e.Encode(list)
	case len(args) == 2 && args[0] == "inspect":
		d, err := agent.Inspect(cfg, "", args[1])
		if err != nil {
			return err
		}
		return e.Encode(d)
	case len(args) == 2 && args[0] == "apply":
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		var in agentproto.TasksApplyArgs
		if err := json.Unmarshal(b, &in); err != nil {
			return fmt.Errorf("%s: %w", args[1], err)
		}
		out, err := t.Apply(context.Background(), in)
		if err != nil {
			return err
		}
		if err := e.Encode(out); err != nil {
			return err
		}
		if len(out.Errors) > 0 {
			return fmt.Errorf("%d tasks with errors", len(out.Errors))
		}
		return nil
	}
	return fmt.Errorf("usage: farranest-agent tasks list | farranest-agent tasks inspect UNIT.service | farranest-agent tasks apply FILE.json")
}

func resticCmd(cfgPath string, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: farranest-agent restic snapshots|stats|ls|check|restore|init ARGS.json")
	}
	cfg, err := agent.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	var in agentproto.ResticArgs
	if err := json.Unmarshal(b, &in); err != nil {
		return fmt.Errorf("%s: %w", args[1], err)
	}
	out, err := agent.NewRestic(cfg, cfg.StateDir).Do(context.Background(), "restic."+args[0], in)
	if err != nil {
		return err
	}
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	return e.Encode(out)
}
