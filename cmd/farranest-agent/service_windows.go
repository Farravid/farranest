package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/farravid/farranest/internal/agent"
)

const svcName = "farranest-agent"

// svcAccount is the service's virtual account: Windows makes it with the
// service, it has no password, belongs to no administrators' group and is
// shared with no other service, unlike LocalService and NetworkService.
const svcAccount = `NT SERVICE\` + svcName

type handler struct{ a *agent.Agent }

// Execute runs the agent as a Windows service. Stop, shutdown and suspend
// all say goodbye to the hub first, so a PC that is switched off or asleep
// shows as off and not as an outage.
func (h handler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { h.a.Run(ctx); close(done) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptPowerEvent}
	for c := range req {
		switch c.Cmd {
		case svc.Interrogate:
			status <- c.CurrentStatus
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			return false, 0
		case svc.PowerEvent:
			switch c.EventType {
			case 4: // PBT_APMSUSPEND
				h.a.Suspend()
			case 7, 18: // PBT_APMRESUMESUSPEND, PBT_APMRESUMEAUTOMATIC
				h.a.Resume()
			}
		}
	}
	return false, 0
}

func isService() bool {
	is, err := svc.IsWindowsService()
	return err == nil && is
}

func runService(a *agent.Agent) error { return svc.Run(svcName, handler{a}) }

// eventWriter puts each log line in the Application event log: a service has
// no stderr, and Windows keeps that log's size in check.
type eventWriter struct{ l *eventlog.Log }

func (w eventWriter) Write(b []byte) (int, error) {
	line, report := strings.TrimSpace(string(b)), w.l.Info
	switch {
	case strings.Contains(line, "level=ERROR"):
		report = w.l.Error
	case strings.Contains(line, "level=WARN"):
		report = w.l.Warning
	}
	return len(b), report(1, line)
}

func logOutput() io.Writer {
	if isService() {
		if l, err := eventlog.Open(svcName); err == nil {
			return eventWriter{l}
		}
	}
	return os.Stderr
}

// service registers the agent (install; again to update it, which keeps its
// identity) or takes it away (uninstall). install.ps1 starts it afterwards,
// once the account can read its configuration.
func service(cmd string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(svcName)
	if err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}
	if cmd == "uninstall" {
		if err != nil {
			return err
		}
		defer s.Close()
		return remove(s)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	want := mgr.Config{
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		DisplayName:      "Farranest agent",
		Description:      "Sends this machine's metrics to Farranest. It only measures.",
		ServiceStartName: svcAccount,
	}
	if s == nil {
		s, err = m.CreateService(svcName, exe, want, "run")
	} else {
		want.BinaryPathName = syscall.EscapeArg(exe) + " run"
		err = s.UpdateConfig(want)
	}
	if err != nil {
		return err
	}
	defer s.Close()
	if err := dropPrivileges(s); err != nil {
		return fmt.Errorf("could not limit the service's privileges: %w", err)
	}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 10 * time.Second}}, 86400); err != nil {
		return err
	}
	eventlog.Remove(svcName) // fails when it was not there
	return eventlog.InstallAsEventCreate(svcName, eventlog.Info|eventlog.Warning|eventlog.Error)
}

// dropPrivileges leaves the service only the privilege to go through folders,
// which every user has. By default a virtual account also gets
// SeImpersonatePrivilege, the usual way from a service to SYSTEM.
func dropPrivileges(s *mgr.Service) error {
	list := append(utf16.Encode([]rune("SeChangeNotifyPrivilege")), 0, 0)
	info := struct{ privileges *uint16 }{&list[0]}
	return windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_REQUIRED_PRIVILEGES_INFO, (*byte)(unsafe.Pointer(&info)))
}

func remove(s *mgr.Service) error {
	s.Control(svc.Stop) // fails when it is already stopped
	for range 40 {
		if st, err := s.Query(); err != nil || st.State == svc.Stopped {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	eventlog.Remove(svcName)
	return s.Delete()
}
