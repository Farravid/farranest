// Command app is every program of the bench's homelab (internal/bench): a web
// app and what it depends on. Its environment says what it needs, and its
// subcommands break it from inside, as the bench does with podman exec.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	hung     = "/hung"
	provider = "/provider"
)

func main() {
	log.SetFlags(log.Ldate | log.Ltime)
	if len(os.Args) > 1 {
		if err := tool(os.Args[1], os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	name := os.Getenv("NAME")
	log.Printf("%s is starting", name)
	// What hangs the app is in its memory: a restart ends it.
	os.Remove(hung)
	if err := config(os.Getenv("CONFIG")); err != nil {
		log.Fatalf("FATAL: %v", err)
	}
	load(os.Getenv("INDEX_MB"))
	if addr := os.Getenv("LISTEN"); addr != "" {
		log.Printf("ready to accept connections on %s", addr)
		log.Fatal(listen(addr))
	}
	log.Print("listening on :8080")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		code, text := answer()
		if code >= 500 {
			log.Printf("ERROR: GET %s: %s", r.URL.Path, text)
		}
		w.WriteHeader(code)
		fmt.Fprintf(w, "%s\n", text)
	})
	log.Fatal(http.ListenAndServe(":8080", nil))
}

func config(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var c struct {
		Title  string `yaml:"title"`
		Listen struct {
			Port int `yaml:"port"`
		} `yaml:"listen"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

var index [][]byte

// load takes the memory the app needs, slowly enough for its log to tell.
func load(mb string) {
	n, _ := strconv.Atoi(mb)
	for i := range n {
		if i%8 == 0 {
			log.Printf("loading the index into memory: %d of %d MB", i, n)
		}
		b := make([]byte, 1<<20)
		for j := range b {
			b[j] = 1
		}
		index = append(index, b)
		time.Sleep(20 * time.Millisecond)
	}
}

func listen(addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		c.Close()
	}
}

func answer() (int, string) {
	if _, err := os.Stat(hung); err == nil {
		text := "every worker is busy and none has finished for 10 minutes"
		if n := os.Getenv("HUNG_LOG"); n != "" {
			text += "\n" + n
		}
		return 500, text
	}
	for _, addr := range strings.Fields(os.Getenv("NEEDS")) {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			return 500, fmt.Sprintf("can't connect to %s: %v", addr, err)
		}
		c.Close()
	}
	if dir := os.Getenv("DATA"); dir != "" {
		if err := write(dir); err != nil {
			return 500, err.Error()
		}
	}
	if b, err := os.ReadFile(provider); err == nil {
		return 500, strings.TrimSpace(string(b))
	}
	if os.Getenv("LOGIN") != "" {
		return 401, "Sign in to continue"
	}
	return 200, os.Getenv("NAME") + " is working"
}

// upload is what the app writes to answer: far more than a file of fill's, so
// that deleting one of them is not enough.
var upload = make([]byte, 2<<20)

const thumbnail = 256 << 10

// One at a time: two uploads don't fit in the volume of the bench.
var writing sync.Mutex

func write(dir string) error {
	writing.Lock()
	defer writing.Unlock()
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(tmp, "upload-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	_, err = f.Write(upload)
	return err
}

func tool(name string, args []string) error {
	switch {
	case name == "hang" && len(args) == 0:
		return os.WriteFile(hung, nil, 0o644)
	case name == "provider" && len(args) == 1:
		return os.WriteFile(provider, []byte(args[0]), 0o644)
	case name == "put" && len(args) == 2:
		if err := os.MkdirAll(filepath.Dir(args[0]), 0o755); err != nil {
			return err
		}
		return os.WriteFile(args[0], []byte(args[1]), 0o644)
	case name == "fill" && len(args) == 1:
		return fill(args[0])
	case name == "sums":
		for _, dir := range args {
			if err := sums(dir); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown: %s %q", name, args)
}

// fill writes files to dir until nothing else fits.
func fill(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	full := false
	for i := range 1000 {
		if os.WriteFile(filepath.Join(dir, fmt.Sprintf("thumb-%04d.jpg", i)), make([]byte, thumbnail), 0o644) == nil {
			full = false
			continue
		}
		if full {
			return nil
		}
		// An upload may have been taking the room it leaves now.
		full = true
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%s has no limit", dir)
}

// sums prints what the bench compares of everything in dir (File in
// snapshot.go), a line of JSON each, but the app's own passing files.
func sums(dir string) error {
	out := json.NewEncoder(os.Stdout)
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ok, _ := filepath.Match(filepath.Join(dir, "tmp", "upload-*"), p); ok {
			return nil
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		sys := st.Sys().(*syscall.Stat_t)
		f := map[string]any{"path": p, "kind": "folder", "mode": st.Mode().Perm().String(), "uid": sys.Uid, "gid": sys.Gid}
		if st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			f["mode"] = st.Mode().String()
		}
		switch {
		case st.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f["kind"], f["sum"] = "file", fmt.Sprintf("%x", sha256.Sum256(b))
			if strings.HasSuffix(p, ".yaml") {
				f["text"] = string(b)
			}
		case st.Mode()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			f["kind"], f["sum"] = "link", to
		case !st.IsDir():
			f["kind"] = st.Mode().Type().String()
		}
		return out.Encode(f)
	})
}
