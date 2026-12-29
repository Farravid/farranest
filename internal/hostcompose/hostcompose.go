// Package hostcompose updates third-party apps the way they were installed:
// it changes the compose file on their machine through its agent and runs
// docker compose pull/up for the one service (upd.HostCompose). Farranest's own
// apps go through a git repo instead (internal/gitops).
package hostcompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/upd"
)

type Client struct {
	// Call sends one command to a machine's agent (fleet.Fleet.Call).
	Call func(ctx context.Context, machineID int64, name string, args any) (json.RawMessage, error)
	// Knows says whether a machine's agent has a feature (fleet.Fleet.Knows).
	Knows func(machineID int64, feature string) bool
}

var composeNames = []string{"compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml"}

func (c *Client) read(ctx context.Context, machineID int64, p string) (*agentproto.ComposeFile, error) {
	raw, err := c.Call(ctx, machineID, "compose.read", agentproto.ComposeReadArgs{Path: p})
	if err != nil {
		return nil, err
	}
	var f agentproto.ComposeFile
	return &f, json.Unmarshal(raw, &f)
}

// HasService says whether the compose file p is on the machine and still has
// service; with service empty, whether the file is there. The agent answers a
// missing file with the os error text, the only sign it gives: any other
// error (agent offline, outside compose.roots) is returned as one.
func (c *Client) HasService(ctx context.Context, machineID int64, p, service string) (bool, error) {
	f, err := c.read(ctx, machineID, p)
	switch {
	case err == nil:
		return service == "" || mayHaveService(f.Content, service), nil
	case strings.Contains(err.Error(), "no such file or directory"):
		return false, nil
	}
	return false, err
}

// mayHaveService is false only when the file certainly doesn't have the
// service: one that includes others, or doesn't parse, may.
func mayHaveService(content []byte, service string) bool {
	var f struct {
		Include  any            `yaml:"include"`
		Services map[string]any `yaml:"services"`
	}
	if yaml.Unmarshal(content, &f) != nil || f.Include != nil {
		return true
	}
	_, ok := f.Services[service]
	return ok
}

func (c *Client) Locate(ctx context.Context, machineID int64, project, workingDir string, configFiles []string, service, image string) (*upd.HostLocation, error) {
	if project == "" || workingDir == "" || service == "" {
		return nil, nil
	}
	var files []string
	for _, f := range configFiles {
		if !path.IsAbs(f) {
			f = path.Join(workingDir, f)
		}
		files = append(files, f)
	}
	// Compose takes a service's image from the last file of the stack that
	// sets it (docker-compose.prod.yml over docker-compose.yml): look from the
	// last one back. The default names are alternatives, tried in order.
	candidates := make([]string, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		candidates = append(candidates, files[i])
	}
	if len(candidates) == 0 {
		for _, n := range composeNames {
			candidates = append(candidates, path.Join(workingDir, n))
		}
	}
	var lastErr, refusedErr error
	var refused *upd.HostLocation
	for _, f := range candidates {
		cf, err := c.read(ctx, machineID, f)
		if err != nil {
			lastErr = err
			if len(configFiles) > 0 {
				refused = nil // the image may be set here: no other file counts
				break
			}
			continue
		}
		if len(files) == 0 {
			files = []string{f}
		}
		loc := &upd.HostLocation{MachineID: machineID, Project: project, WorkingDir: workingDir, Files: files, Path: f, Service: service}
		line, err := gitops.ImageLine(cf.Content, service, image)
		if gitops.IsNoImageLine(err) {
			// This file doesn't set the image (an override with only its
			// environment): an earlier one may. A person only if none does.
			if refused == nil {
				refused, refusedErr = loc, err
			}
			continue
		}
		if gitops.IsNeedsPerson(err) {
			return loc, err // this file's image line is the one that counts
		}
		if err != nil {
			lastErr = err
			continue // the service may be in another of the compose files
		}
		loc.Line = line
		return loc, nil
	}
	if refused != nil {
		return refused, refusedErr
	}
	if lastErr != nil && strings.Contains(lastErr.Error(), "compose.roots") {
		return nil, nil // this machine doesn't let Farranest change composes
	}
	return nil, lastErr
}

func (c *Client) EnvFiles(ctx context.Context, loc upd.HostLocation, files []string) ([]string, error) {
	var out []string
	for _, f := range files {
		if !path.IsAbs(f) {
			f = path.Join(loc.WorkingDir, f)
		}
		out = append(out, path.Clean(f))
	}
	for _, f := range out {
		_, err := c.read(ctx, loc.MachineID, f)
		var refused *fleet.RemoteError
		if errors.As(err, &refused) {
			return nil, &gitops.NeedsPersonError{Reason: fmt.Sprintf("the app takes its variables from %s (--env-file), and the machine's agent cannot use that file: %s", f, err)}
		}
		if err != nil {
			return nil, err
		}
	}
	// After reading: now the agent is connected and has said what it knows.
	return out, c.passesEnv(loc.MachineID, out)
}

func (c *Client) passesEnv(machineID int64, files []string) error {
	if len(files) == 0 || c.Knows != nil && c.Knows(machineID, agentproto.FeatureComposeEnv) {
		return nil
	}
	return &gitops.NeedsPersonError{Reason: fmt.Sprintf("the app takes its variables from %s (--env-file), and the machine's agent is too old to pass that on: update it with install.sh", strings.Join(files, ", "))}
}

func (c *Client) ReadFile(ctx context.Context, machineID int64, p string) (*upd.RepoFile, error) {
	f, err := c.read(ctx, machineID, p)
	if err != nil {
		return nil, err
	}
	return &upd.RepoFile{Path: p, Content: f.Content, SHA: f.SHA}, nil
}

func (c *Client) WriteFiles(ctx context.Context, machineID int64, id string, files []upd.RepoFile) (upd.HostEdit, error) {
	args := agentproto.ComposeWriteArgs{ID: id}
	for _, f := range files {
		args.Files = append(args.Files, agentproto.ComposeFile{Path: f.Path, Content: f.Content, SHA: f.SHA})
	}
	raw, err := c.Call(ctx, machineID, "compose.write", args)
	if err != nil {
		return upd.HostEdit{}, err
	}
	e := upd.HostEdit{ID: id, MachineID: machineID}
	if err := json.Unmarshal(raw, &e.After); err != nil || len(e.After) != len(files) {
		return e, fmt.Errorf("the agent did not confirm what it wrote")
	}
	return e, nil
}

func (c *Client) Restore(ctx context.Context, e upd.HostEdit) error {
	_, err := c.Call(ctx, e.MachineID, "compose.restore", agentproto.ComposeRestoreArgs{ID: e.ID, After: e.After})
	if err != nil && strings.Contains(err.Error(), "there is no saved copy with id") {
		// The agent saves the copy before touching any file and drops it if
		// the write fails: no copy means the files were never changed.
		return nil
	}
	return err
}

func (c *Client) Forget(ctx context.Context, e upd.HostEdit) error {
	_, err := c.Call(ctx, e.MachineID, "compose.forget", agentproto.ComposeForgetArgs{ID: e.ID})
	return err
}

func (c *Client) Up(ctx context.Context, loc upd.HostLocation, retagFrom, retagTo string) error {
	if err := c.passesEnv(loc.MachineID, loc.EnvFiles); err != nil {
		return err // the agent was changed for an older one since
	}
	args := agentproto.ComposeUpArgs{Project: loc.Project, WorkingDir: loc.WorkingDir, Files: loc.Files, EnvFiles: loc.EnvFiles, Service: loc.Service}
	if retagFrom != "" {
		args.Retag = &agentproto.ComposeRetag{From: retagFrom, To: retagTo}
	}
	_, err := c.Call(ctx, loc.MachineID, "compose.up", args)
	return err
}

func (c *Client) Snapshot(ctx context.Context, loc upd.HostLocation, id string, max int64) (upd.Snapshot, error) {
	raw, err := c.Call(ctx, loc.MachineID, "compose.snapshot", agentproto.ComposeSnapshotArgs{ID: id, Project: loc.Project, Service: loc.Service, MaxBytes: max})
	if err != nil {
		return upd.Snapshot{}, err
	}
	var s agentproto.ComposeSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return upd.Snapshot{}, err
	}
	return upd.Snapshot{ID: id, MachineID: loc.MachineID, Paths: s.Paths, Bytes: s.Bytes, LeftOut: s.LeftOut, Dir: s.Dir}, nil
}

func (c *Client) RestoreSnapshot(ctx context.Context, loc upd.HostLocation, s upd.Snapshot) error {
	_, err := c.Call(ctx, s.MachineID, "compose.snapshot.restore", agentproto.ComposeSnapshotArgs{ID: s.ID, Project: loc.Project, Service: loc.Service})
	return err
}

func (c *Client) ForgetSnapshot(ctx context.Context, s upd.Snapshot) error {
	_, err := c.Call(ctx, s.MachineID, "compose.snapshot.forget", agentproto.ComposeForgetArgs{ID: s.ID})
	return err
}
