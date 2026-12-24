// Command docker is the one of the bench's homelab, whose containers are
// podman's: the commands farranest-agent runs to change an app, on the part of
// Compose the bench knows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/bench/compose"
)

const socket = "/run/podman/podman.sock"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func podman(args ...string) error {
	c := exec.Command("podman", append([]string{"--url", "unix://" + socket}, args...)...)
	// The agent is not root, whose home podman would look in.
	c.Env = append(os.Environ(), "HOME=/tmp/docker", "XDG_CONFIG_HOME=", "XDG_RUNTIME_DIR=/tmp/docker")
	if err := os.MkdirAll("/tmp/docker", 0o700); err != nil {
		return err
	}
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	return c.Run()
}

// inspect is Docker's answer, that podman's own API gives too.
func inspect(container string) (json.RawMessage, error) {
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	r, err := c.Get("http://podman/v1.41/containers/" + url.PathEscape(container) + "/json")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err == nil && r.StatusCode != http.StatusOK {
		err = fmt.Errorf("Error: No such container: %s", container)
	}
	return b, err
}

func run(args []string) error {
	switch {
	case len(args) == 3 && args[0] == "container" && args[1] == "inspect":
		b, err := inspect(args[2])
		if err == nil {
			fmt.Printf("[%s]\n", b)
		}
		return err
	case len(args) > 0 && (args[0] == "image" || args[0] == "restart"):
		return podman(args...)
	case len(args) > 0 && args[0] == "compose":
		return project(args[1:])
	}
	return fmt.Errorf("docker: unknown command: %q", args)
}

func project(args []string) error {
	fs := flag.NewFlagSet("compose", flag.ContinueOnError)
	fs.String("profile", "", "") // the bench has none, nor variables
	name, dir, file := fs.String("p", "", ""), fs.String("project-directory", "", ""), fs.String("f", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *dir == "" || fs.NArg() == 0 {
		return errors.New("compose: without project, folder or command")
	}
	var b []byte
	var err error
	if *file == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(*file)
	}
	if err != nil {
		return err
	}
	var c compose.Compose
	if err := compose.Strict(string(b), &c); err != nil {
		return err
	}
	if _, err := c.Order(); err != nil {
		return err
	}
	rest := fs.Args()[1:]
	up := []string{"-d", "--no-deps", "--no-build", "--pull", "never"}
	switch cmd := fs.Arg(0); {
	case cmd == "config" && (slices.Equal(rest, []string{"--format", "json"}) || slices.Equal(rest, []string{"--no-interpolate", "--format", "json"})):
		m := map[string]any{}
		if err := yaml.Unmarshal(b, &m); err != nil {
			return err
		}
		m["name"] = *name
		return json.NewEncoder(os.Stdout).Encode(m)
	case cmd == "config" && len(rest) == 2 && rest[0] == "--hash":
		s, ok := c.Services[rest[1]]
		if !ok {
			return errors.New("no such service: " + rest[1])
		}
		fmt.Println(rest[1], s.Hash())
		return nil
	case cmd == "restart" && len(rest) > 0:
		return podman(append([]string{"restart"}, rest...)...)
	case cmd == "up" && len(rest) > len(up) && slices.Equal(rest[:len(up)], up):
		for _, n := range rest[len(up):] {
			if err := bringUp(c, *name, *dir, n); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("compose: unknown command: %s", strings.Join(fs.Args(), " "))
}

// bringUp creates the container again only if its settings are others.
func bringUp(c compose.Compose, project, dir, name string) error {
	s, ok := c.Services[name]
	if !ok {
		return errors.New("no such service: " + name)
	}
	if b, err := inspect(name); err == nil {
		var is struct {
			Config struct{ Labels map[string]string }
		}
		if err := json.Unmarshal(b, &is); err != nil {
			return err
		}
		if is.Config.Labels["com.docker.compose.config-hash"] == s.Hash() {
			return podman("start", name)
		}
		if err := podman("rm", "-f", "-t", "0", name); err != nil {
			return err
		}
	}
	return podman(c.Create(project, dir, name)...)
}
