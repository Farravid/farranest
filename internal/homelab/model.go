// Package homelab builds the map of how the homelab is put together
// (ARCHITECTURE.md, «Modelo de hechos del homelab»): internet and router →
// networks → machines → containers and native services → proxy routes → LAN
// devices. Every node and edge says where it comes from; it is the fact model behind the MCP
// tools.
package homelab

import (
	"time"
)

type Source struct {
	Kind string    `json:"kind"` // scan, agent, docker, caddy, caddyfile, uptime, inicio, rule, ai, person
	Ref  string    `json:"ref"`
	At   time.Time `json:"at"`
}

type Node struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Layer      string         `json:"layer"`
	Label      string         `json:"label"`
	Sublabel   *string        `json:"sublabel"`
	MachineID  *int64         `json:"machineId"`
	Zone       *string        `json:"zone"`
	Status     string         `json:"status"`
	StatusText *string        `json:"statusText"`
	Props      map[string]any `json:"props"`
	Sources    []Source       `json:"sources"`
	Link       *string        `json:"link"`
	ChangedAt  time.Time      `json:"changedAt"`
}

type Edge struct {
	ID         string   `json:"id"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Kind       string   `json:"kind"`
	Label      *string  `json:"label"`
	Inferred   bool     `json:"inferred"`
	Confidence *float64 `json:"confidence"`
	Why        *string  `json:"why"`
	Sources    []Source `json:"sources"`
}

type Zone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	NodeIDs     []string `json:"nodeIds"`
	Source      string   `json:"source"` // fact | ai
	Confidence  *float64 `json:"confidence"`
	Why         *string  `json:"why"`
}

type Graph struct {
	Version int64     `json:"version"`
	BuiltAt time.Time `json:"builtAt"`
	Zones   []Zone    `json:"zones"`
	Nodes   []Node    `json:"nodes"`
	Edges   []Edge    `json:"edges"`
	// Merged: a scanned device's id → the machine or router it is folded into,
	// so what a person said about the device follows it there.
	Merged map[string]string `json:"-"`
}

type Change struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"` // node_added, node_removed, status_changed, label_changed, edge_added, edge_removed
	NodeID  *string   `json:"nodeId"`
	EdgeID  *string   `json:"edgeId"`
	Label   string    `json:"label"`
	From    *string   `json:"from"`
	To      *string   `json:"to"`
	Summary string    `json:"summary"`
	payload []byte    // the node or edge as it was (removals)
}

type Impact struct {
	NodeIDs []string `json:"nodeIds"`
	Text    string   `json:"text"`
}

type NodeDetail struct {
	Node      Node     `json:"node"`
	Edges     []Edge   `json:"edges"`
	Neighbors []Node   `json:"neighbors"`
	Impact    Impact   `json:"impact"`
	Changes   []Change `json:"changes"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func edgeID(kind, from, to string) string { return kind + ":" + from + ">" + to }
