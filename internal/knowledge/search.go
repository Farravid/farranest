package knowledge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"
)

// Hit is one result of a search.
type Hit struct {
	// Ref is what Read takes: a skill's name, or docs/<page>#<section>.
	Ref      string `json:"ref"`
	Origin   string `json:"origin"`
	Title    string `json:"title"`
	Fragment string `json:"fragment"`
}

// Doc is a whole skill, or a page of the docs or one of its sections.
type Doc struct {
	Ref    string `json:"ref"`
	Origin string `json:"origin"`
	Title  string `json:"title"`
	Text   string `json:"text"`
}

const (
	maxHits = 6
	// maxPage is the longest page given whole; of a longer one, its sections.
	maxPage = 8000
)

// section is a heading and what follows it, up to the next heading.
type section struct {
	page, slug, title, text string
	level                   int
}

func (s section) ref() string {
	if s.slug == "" {
		return "docs/" + s.page
	}
	return "docs/" + s.page + "#" + s.slug
}

func (s *Store) pages() []section {
	names, _ := fs.Glob(s.Docs, "*.md")
	var out []section
	for _, n := range names {
		b, err := fs.ReadFile(s.Docs, n)
		if err == nil {
			out = append(out, split(strings.TrimSuffix(n, ".md"), string(b))...)
		}
	}
	return out
}

// split cuts a page at its headings, with the anchors the website gives them.
func split(page, text string) []section {
	header, body, _ := cutHeader(text)
	var h struct{ Title, Description string }
	yaml.Unmarshal([]byte(header), &h)
	cur := section{page: page, title: h.Title, level: 1}
	lines := []string{h.Description}
	var out []section
	seen := map[string]int{}
	end := func() {
		cur.text = strings.TrimSpace(strings.Join(lines, "\n"))
		out = append(out, cur)
	}
	code := false
	for l := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
		}
		mark, title, ok := strings.Cut(l, " ")
		if code || !ok || (mark != "##" && mark != "###") {
			lines = append(lines, l)
			continue
		}
		end()
		title = strings.TrimSpace(title)
		slug := slugOf(title)
		if n := seen[slug]; n > 0 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
		seen[slugOf(title)]++
		cur = section{page: page, slug: slug, title: h.Title + " › " + strings.ReplaceAll(title, "`", ""), level: len(mark)}
		lines = nil
	}
	end()
	return out
}

func slugOf(title string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-', r == '_', unicode.IsLetter(r), unicode.IsDigit(r):
			return unicode.ToLower(r)
		}
		return -1
	}, title)
}

// Read gives what a ref names.
func (s *Store) Read(ref string) (Doc, bool) {
	for _, k := range s.active() {
		if k.Name == ref {
			return Doc{k.Name, k.Origin, k.Name, k.body}, true
		}
	}
	page, isDoc := strings.CutPrefix(ref, "docs/")
	page, slug, _ := strings.Cut(page, "#")
	if !isDoc {
		return Doc{}, false
	}
	all := slices.DeleteFunc(s.pages(), func(x section) bool { return x.page != page })
	i := slices.IndexFunc(all, func(x section) bool { return x.slug == slug })
	if i < 0 {
		return Doc{}, false
	}
	d := Doc{all[i].ref(), Docs, all[i].title, all[i].text}
	var inside []section
	for _, x := range all[i+1:] {
		if x.level <= all[i].level {
			break
		}
		inside = append(inside, x)
	}
	whole := d.Text
	for _, x := range inside {
		whole += "\n\n" + strings.Repeat("#", x.level) + x.title[strings.LastIndex(x.title, "›")+len("›"):] + "\n\n" + x.text
	}
	if len(whole) <= maxPage {
		d.Text = whole
		return d, true
	}
	d.Text += "\n\nSections, each with its ref:"
	for _, x := range inside {
		d.Text += "\n- " + x.ref()
	}
	return d, true
}

// Search finds fragments with any of the words, the best first. It ignores case
// and accents, and FTS5 alone does it (remove_diacritics).
func (s *Store) Search(ctx context.Context, q string) ([]Hit, error) {
	match := matchOf(q)
	if match == "" {
		return []Hit{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The database is in the memory of its one connection: a request that is
	// cancelled must not take it away.
	ctx = context.WithoutCancel(ctx)
	if err := s.index(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ref, origin, label, snippet(k, 1, '', '', '…', 48) FROM k WHERE k MATCH ? ORDER BY bm25(k, 4.0, 1.0) LIMIT ?`, match, maxHits)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hit{}
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Ref, &h.Origin, &h.Title, &h.Fragment); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// matchOf asks for any of the words. Of a long one the beginning is enough:
// the docs are in English and a person may ask in another language, so
// "archivado" also finds "archived".
func matchOf(q string) string {
	var out []string
	for _, w := range strings.FieldsFunc(q, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) }) {
		r := []rune(w)
		if len(r) < 2 {
			continue
		}
		out = append(out, `"`+w+`"`)
		if len(r) >= 8 {
			out = append(out, `"`+string(r[:len(r)*2/3])+`"*`)
		}
		if len(out) > 40 {
			break
		}
	}
	return strings.Join(out, " OR ")
}

// index rebuilds the table when something in it changed: it takes milliseconds.
func (s *Store) index(ctx context.Context) error {
	skills, pages := s.active(), s.pages()
	h := sha256.New()
	for _, k := range skills {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", k.Name, k.Origin, k.Text)
	}
	sum := hex.EncodeToString(h.Sum(nil)) // the docs don't change while it runs
	if s.db != nil && sum == s.indexed {
		return nil
	}
	if s.db == nil {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			return err
		}
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, `CREATE VIRTUAL TABLE k USING fts5(title, body, ref UNINDEXED, origin UNINDEXED, label UNINDEXED, tokenize='porter unicode61 remove_diacritics 2')`); err != nil {
			db.Close()
			return err
		}
		s.db = db
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM k`); err != nil {
		return err
	}
	add := func(ref, origin, label, title, body string) {
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO k(title,body,ref,origin,label) VALUES(?,?,?,?,?)`, title, body, ref, origin, label)
		}
	}
	for _, k := range skills {
		add(k.Name, k.Origin, k.Name, k.Name+" "+k.Description, k.body)
	}
	for _, p := range pages {
		add(p.ref(), Docs, p.title, p.title, p.text)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.indexed = sum
	return nil
}
