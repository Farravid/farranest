// Package overview keeps each person's Overview layout: which sections of the
// fixed catalog they see and in what order.
package overview

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Section struct {
	ID      string `json:"id"`
	Visible bool   `json:"visible"`
}

// Catalog is every section Overview can show, in the default order and with
// the default visibility. The web draws them; the server only stores choices.
var Catalog = []Section{
	{"status", true},
	{"attention", true},
	{"waiting", true},
	{"machines", true},
	{"services", true},
	{"map", true},
	{"jobs", true},
	{"updates", true},
	{"weather", false},
}

type Layout struct {
	Sections []Section `json:"sections"`
	// Custom is false while the person has never saved (or has reset).
	Custom bool `json:"custom"`
}

func Default() Layout { return Layout{Sections: append([]Section(nil), Catalog...)} }

var ErrInvalid = errors.New("invalid layout")

// renamed are ids older versions saved, with the section that took their
// place: «Where things live» (tree) became the map summary in 0.1.0.
var renamed = map[string]string{"tree": "map"}

// complete keeps the given order and appends the catalog sections it lacks,
// with their default visibility. strict refuses unknown or repeated ids;
// otherwise they are dropped (a section a newer version removed).
func complete(in []Section, strict bool) ([]Section, error) {
	known := map[string]bool{}
	for _, s := range Catalog {
		known[s.ID] = true
	}
	seen := map[string]bool{}
	out := make([]Section, 0, len(Catalog))
	for _, s := range in {
		if to, ok := renamed[s.ID]; ok {
			s.ID = to
		}
		if !known[s.ID] || seen[s.ID] {
			if strict {
				return nil, fmt.Errorf("%w: section %q unknown or repeated", ErrInvalid, s.ID)
			}
			continue
		}
		seen[s.ID] = true
		out = append(out, s)
	}
	for _, s := range Catalog {
		if !seen[s.ID] {
			out = append(out, s)
		}
	}
	return out, nil
}

type Prefs struct{ DB *sql.DB }

func (p *Prefs) Get(ctx context.Context, userID int64) (Layout, error) {
	var raw string
	err := p.DB.QueryRowContext(ctx, `SELECT sections FROM overview_layouts WHERE user_id=?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Default(), nil
	}
	if err != nil {
		return Layout{}, err
	}
	var in []Section
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return Default(), nil
	}
	out, _ := complete(in, false)
	return Layout{Sections: out, Custom: true}, nil
}

func (p *Prefs) Save(ctx context.Context, userID int64, in []Section) (Layout, error) {
	out, err := complete(in, true)
	if err != nil {
		return Layout{}, err
	}
	b, _ := json.Marshal(out)
	_, err = p.DB.ExecContext(ctx, `INSERT INTO overview_layouts(user_id, sections, updated_at) VALUES (?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET sections=excluded.sections, updated_at=excluded.updated_at`, userID, string(b), time.Now().Unix())
	if err != nil {
		return Layout{}, err
	}
	return Layout{Sections: out, Custom: true}, nil
}

func (p *Prefs) Reset(ctx context.Context, userID int64) error {
	_, err := p.DB.ExecContext(ctx, `DELETE FROM overview_layouts WHERE user_id=?`, userID)
	return err
}
