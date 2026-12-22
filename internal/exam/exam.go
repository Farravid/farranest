// Package exam holds the cases that measure Farranest's AI agents and the
// runner that asks them to a real model (README.md). Only tests import it.
package exam

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"

	"gopkg.in/yaml.v3"
)

//go:embed cases
var files embed.FS

const (
	Adjustment = "adjustment"
	Reserved   = "reserved"
)

// Case is what every case of every exam says; each exam embeds it (inline)
// next to its own fields.
type Case struct {
	ID   string `yaml:"id"`
	Type string `yaml:"type"`
	Want string `yaml:"want"`
	// Source and License are those of the real text it quotes.
	Source  string `yaml:"source"`
	License string `yaml:"license"`
	// Quotes are the literal pieces of the case that prove Want.
	Quotes map[string]string `yaml:"quotes"`
	Why    string            `yaml:"why"`

	group, exam, hash string
}

func (c *Case) base() *Case { return c }

// File is a file of the case's exam: its release notes.
func (c *Case) File(name string) string {
	b, err := files.ReadFile("cases/" + c.group + "/" + c.exam + "/notes/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Subject is a pointer to an exam's own case type, with Case embedded.
type Subject[T any] interface {
	*T
	base() *Case
}

// Load reads the cases of one exam.
func Load[T any, P Subject[T]](group, exam string) ([]T, error) {
	raw, err := files.ReadFile("cases/" + group + "/" + exam + "/cases.yaml")
	if err != nil {
		return nil, err
	}
	var nodes []yaml.Node
	if err := yaml.Unmarshal(raw, &nodes); err != nil {
		return nil, fmt.Errorf("%s/%s: %w", group, exam, err)
	}
	out := make([]T, len(nodes))
	for i := range nodes {
		if err := nodes[i].Decode(&out[i]); err != nil {
			return nil, fmt.Errorf("%s/%s: case %d: %w", group, exam, i+1, err)
		}
		c := P(&out[i]).base()
		c.group, c.exam = group, exam
		h := sha256.New()
		for _, s := range c.texts(&nodes[i]) {
			fmt.Fprintf(h, "%d:%s", len(s), s)
		}
		c.hash = hex.EncodeToString(h.Sum(nil))[:12]
	}
	return out, nil
}

// texts are the strings of a case, with the content of the files it names.
func (c *Case) texts(n *yaml.Node) []string {
	if n.Kind == yaml.ScalarNode {
		out := []string{n.Value}
		if b, err := files.ReadFile("cases/" + c.group + "/" + c.exam + "/notes/" + n.Value); err == nil {
			out = append(out, string(b))
		}
		return out
	}
	var out []string
	for _, k := range n.Content {
		out = append(out, c.texts(k)...)
	}
	return out
}
