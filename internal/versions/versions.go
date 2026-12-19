package versions

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

// Defaults for inferred strategies (ARCHITECTURE.md, «Estrategias»).
const (
	DefaultAuto       = "patch"
	DefaultMinAgeDays = 3
)

var databases = []string{
	"postgres", "postgresql", "postgis", "pgvector", "pgvecto-rs", "timescaledb", "mariadb", "mysql", "percona",
	"mongo", "mongodb", "redis", "valkey", "keydb", "dragonfly", "influxdb", "clickhouse", "elasticsearch",
	"opensearch", "cassandra", "couchdb", "cockroach", "neo4j", "etcd", "questdb", "surrealdb", "memcached",
	// Search and vector engines: their data files change format between
	// versions (Meilisearch refuses a database from another version).
	"meilisearch", "qdrant", "typesense", "weaviate", "milvus",
}

// IsDatabase reports whether a repository is a database image (their
// majors and minors are never applied without a person).
func IsDatabase(repo string) bool {
	name := strings.ToLower(repo)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	for _, d := range databases {
		if name == d || strings.HasPrefix(name, d+"-") || strings.HasSuffix(name, "-"+d) || strings.Contains(name, d) && len(d) >= 5 {
			return true
		}
	}
	return false
}

var floating = map[string]bool{
	"latest": true, "stable": true, "main": true, "master": true, "edge": true, "nightly": true, "release": true,
	"lts": true, "mainline": true, "current": true, "develop": true, "dev": true, "beta": true, "alpine": true,
	"slim": true, "production": true, "prod": true,
}

// IsFloating: tags that move to new builds under the same name (latest,
// stable, a lone major like "16" or "16-alpine").
func IsFloating(tag string) bool {
	t := strings.ToLower(tag)
	if floating[t] {
		return true
	}
	if v, ok := Parse(tag); ok && v.Parts == 1 && v.Pre == "" {
		return true
	}
	return false
}

var changeRank = map[string]int{}

func init() {
	for i, c := range upd.ChangeOrder {
		changeRank[c] = i
	}
}

// Infer picks a strategy from the reference and the farranest.update.* labels.
func Infer(ref upd.ImageRef, labels map[string]string) upd.Strategy {
	isDB := IsDatabase(ref.Repository)
	s := upd.Strategy{Auto: DefaultAuto, MinAgeDays: DefaultMinAgeDays, Source: "inferred"}
	switch {
	case ref.Digest != "":
		s.Kind, s.Reason = "pinned", "The image is pinned by digest in the compose file: Farranest never touches it."
	case IsFloating(ref.Tag):
		s.Kind, s.Reason = "digest", fmt.Sprintf("The tag “%s” is reused for new versions: its digest is followed.", ref.Tag)
	default:
		if v, ok := Parse(ref.Tag); ok && v.Parts >= 2 && v.Pre == "" {
			core := coreString(v)
			s.Kind = "semver"
			if isDB {
				s.Constraint = "~" + core
				s.Reason = fmt.Sprintf("This is a database: patch releases of %s only; you decide the major changes.", core)
			} else {
				s.Constraint = "^" + core
				if v.Nums[0] == 0 {
					s.Reason = fmt.Sprintf("Version 0.x: versions %d.%d.x from %s are accepted; in a 0.x release, raising the second number can break things.", v.Nums[0], v.Nums[1], core)
				} else {
					s.Reason = fmt.Sprintf("Semantic version: versions %d.x from %s are accepted.", v.Nums[0], core)
				}
			}
		} else {
			s.Kind, s.Reason = "pinned", fmt.Sprintf("The tag “%s” does not follow a version format: it does not update by itself.", ref.Tag)
		}
	}
	applyWUD(&s, ref, labels)
	applyLabels(&s, labels)
	return s
}

// applyWUD reads the labels of What's Up Docker, so a homelab coming from WUD
// keeps the tag ranges it already tested and which containers update alone.
// farranest.update.* labels still win.
func applyWUD(s *upd.Strategy, ref upd.ImageRef, labels map[string]string) {
	has := false
	for k := range labels {
		if strings.HasPrefix(k, "wud.") {
			has = true
			break
		}
	}
	if !has || ref.Digest != "" {
		return
	}
	s.Source = "label"
	if strings.EqualFold(strings.TrimSpace(labels["wud.watch"]), "false") {
		s.Kind, s.Constraint, s.Pattern, s.Auto = "pinned", "", "", "none"
		s.Reason = "Marked wud.watch=false: never touched."
		return
	}
	var what string
	if inc := strings.TrimSpace(labels["wud.tag.include"]); inc != "" {
		p := strings.TrimSuffix(strings.TrimPrefix(inc, "^"), "$")
		if _, err := regexp.Compile("^(?:" + p + ")$"); err == nil {
			if p == regexp.QuoteMeta(ref.Tag) {
				// A range that is only the current tag: WUD followed its digest.
				s.Kind, s.Constraint, s.Pattern = "digest", "", ""
				what = fmt.Sprintf("the digest of “%s” is followed", ref.Tag)
			} else {
				s.Kind, s.Constraint = "pattern", ""
				s.Pattern, what = openRange(p, ref)
			}
		}
	}
	// WUD only changed the containers listed in one of its docker or
	// dockercompose triggers; «:patch» and the like cap the change.
	s.Auto = "none"
	for _, t := range strings.Split(labels["wud.trigger.include"], ",") {
		name, level, _ := strings.Cut(strings.TrimSpace(t), ":")
		typ, _, _ := strings.Cut(strings.ToLower(name), ".")
		if typ != "dockercompose" && typ != "docker" {
			continue
		}
		switch level = strings.ToLower(strings.TrimSpace(level)); level {
		case "patch", "minor", "major":
			s.Auto = level
		default:
			s.Auto = "major"
		}
	}
	alone := "it does not update by itself"
	if s.Auto != "none" {
		alone = fmt.Sprintf("it updates by itself up to %s changes", s.Auto)
		if s.Kind == "digest" {
			alone = "it updates by itself"
		}
	}
	if what == "" {
		s.Reason = fmt.Sprintf("WUD labels: %s.", alone)
		return
	}
	s.Reason = fmt.Sprintf("WUD labels: %s; %s.", what, alone)
}

// oneMajorAtATime: apps that refuse to skip a major on upgrade.
var oneMajorAtATime = map[string]bool{"nextcloud": true}

// openRange drops the version cap of a WUD range and keeps the shape of the
// tag: the literal numbers of the version it starts with become \d+
// (35\.\d+\.\d+-apache → \d+\.\d+\.\d+-apache; _v2 after it stays). A
// database keeps its range: Postgres 16's data doesn't start on 17. An app in
// oneMajorAtATime reaches the next major only. A range that doesn't start
// with a version stays as it is.
func openRange(p string, ref upd.ImageRef) (string, string) {
	kept := fmt.Sprintf("only tags matching %s", p)
	if IsDatabase(ref.Repository) {
		return p, fmt.Sprintf("only tags matching %s (it is a database: it goes no further)", p)
	}
	repo := ref.Repository[strings.LastIndex(ref.Repository, "/")+1:]
	next := ""
	if oneMajorAtATime[repo] {
		v, ok := Parse(ref.Tag)
		if !ok {
			return p, kept
		}
		next = fmt.Sprintf("(?:%d|%d)", v.Nums[0], v.Nums[0]+1)
	}
	var out strings.Builder
	i, n := 0, 0
	if strings.HasPrefix(p, "v") {
		out.WriteByte('v')
		i = 1
	}
	for i < len(p) {
		j := i
		switch {
		case strings.HasPrefix(p[i:], `\.`):
			out.WriteString(`\.`)
			i += 2
			continue
		case strings.HasPrefix(p[i:], `\d`):
			j = i + 2
			if j < len(p) && (p[j] == '+' || p[j] == '*') {
				j++
			} else if j < len(p) && p[j] == '{' {
				k := strings.IndexByte(p[j:], '}')
				if k < 0 {
					return p, kept
				}
				j += k + 1
			}
		case p[i] >= '0' && p[i] <= '9':
			for j < len(p) && p[j] >= '0' && p[j] <= '9' {
				j++
			}
		}
		if j == i {
			break // the version is over: the rest is the tag's shape
		}
		switch tok := p[i:j]; {
		case n == 0 && next != "":
			out.WriteString(next)
		case tok[0] == '\\':
			out.WriteString(tok)
		default:
			out.WriteString(`\d+`)
		}
		i, n = j, n+1
	}
	out.WriteString(p[i:])
	open := out.String()
	if _, err := regexp.Compile("^(?:" + open + ")$"); err != nil || open == p {
		return p, kept
	}
	if next != "" {
		return open, fmt.Sprintf("tags shaped like %s, up to the next major (it does not allow skipping any)", p)
	}
	return open, fmt.Sprintf("tags shaped like %s, with no version cap", p)
}

func coreString(v Version) string {
	parts := make([]string, 0, v.Parts)
	for i := 0; i < v.Parts && i < 3; i++ {
		parts = append(parts, strconv.Itoa(v.Nums[i]))
	}
	return strings.Join(parts, ".")
}

func applyLabels(s *upd.Strategy, labels map[string]string) {
	if len(labels) == 0 {
		return
	}
	changed := false
	if k := strings.ToLower(strings.TrimSpace(labels["farranest.update.strategy"])); k == "digest" || k == "semver" || k == "pattern" || k == "pinned" {
		s.Kind, changed = k, true
	}
	if c := strings.TrimSpace(labels["farranest.update.constraint"]); c != "" {
		if _, ok := ParseConstraint(c); ok {
			s.Constraint, changed = c, true
			if s.Kind != "pinned" && labels["farranest.update.strategy"] == "" {
				s.Kind = "semver"
			}
		}
	}
	if p := strings.TrimSpace(labels["farranest.update.pattern"]); p != "" {
		if _, err := regexp.Compile("^(?:" + p + ")$"); err == nil {
			s.Pattern, changed = p, true
			if labels["farranest.update.strategy"] == "" {
				s.Kind = "pattern"
			}
		}
	}
	if a := strings.ToLower(strings.TrimSpace(labels["farranest.update.auto"])); a == "none" || changeRank[a] > 0 || a == "digest" {
		if a == "other" {
			a = "major"
		}
		s.Auto, changed = a, true
	}
	if m := strings.TrimSpace(labels["farranest.update.min-age"]); m != "" {
		if n, err := strconv.Atoi(strings.TrimSuffix(m, "d")); err == nil && n >= 0 && n <= 365 {
			s.MinAgeDays, changed = n, true
		}
	}
	if changed {
		switch s.Kind {
		case "pinned", "digest":
			s.Constraint, s.Pattern = "", ""
		case "pattern":
			s.Constraint = ""
		case "semver":
			s.Pattern = ""
		}
		s.Source = "label"
		s.Reason = "Configured with farranest.update.* labels in the compose file."
		if s.Kind == "pinned" {
			s.Reason = "Marked as fixed with farranest.update.strategy=pinned: never touched."
		}
	}
}

// Classify says how big the jump from one tag to another is: digest (same
// tag), patch, minor, major, or other (not comparable).
func Classify(from, to string) string {
	if from == to {
		return "digest"
	}
	a, ok1 := Parse(from)
	b, ok2 := Parse(to)
	if !ok1 || !ok2 || a.Family != b.Family {
		return "other"
	}
	switch {
	case a.Nums[0] != b.Nums[0]:
		return "major"
	case a.Nums[1] != b.Nums[1] && a.Nums[0] == 0:
		// In 0.x the second number is the one that may break (semver §4).
		return "major"
	case a.Nums[1] != b.Nums[1]:
		return "minor"
	}
	return "patch"
}

// Newest returns the newest version of the same kind as the current one,
// whatever the strategy allows, or "" if there is none. Farranest shows it when
// the strategy keeps it out, so a person can decide to go there. What the
// current tag already moves to is not newer: v3 runs v3.4.3 by itself.
func Newest(current upd.ImageRef, tags []string) string {
	cur, ok := Parse(current.Tag)
	if !ok {
		return ""
	}
	var best Version
	for _, t := range tags {
		v, ok := Parse(t)
		if !ok || v.Family != cur.Family || (v.Pre != "" && cur.Pre == "") || v.Parts < min(cur.Parts, 3) {
			continue
		}
		if Compare(v, cur) <= 0 || covers(cur, v) || !sameScheme(cur, v) {
			continue
		}
		if c := Compare(v, best); best.Raw == "" || c > 0 || c == 0 && writtenBetter(cur, v, best) {
			best = v
		}
	}
	return best.Raw
}

// IsVersion reports whether a tag reads as a version (not "latest").
func IsVersion(tag string) bool {
	_, ok := Parse(tag)
	return ok
}

// sameScheme: a first number of four digits or more is a year or a build
// date (alpine:3 next to its 20240923 snapshots, 2026.11 next to 20240923),
// so it only compares with one of the same length. A threshold on the major
// would hide real jumps; a length mismatch never is one (16 → 17, 9 → 10).
func sameScheme(a, b Version) bool {
	la, lb := len(strconv.Itoa(a.Nums[0])), len(strconv.Itoa(b.Nums[0]))
	return la == lb || la < 4 && lb < 4
}

// writtenBetter breaks a tie between two tags of the same version (v4,
// v4.0.0, 4.0.0): the one written like the current tag, then the full one,
// which says which release it is.
func writtenBetter(cur, v, best Version) bool {
	if (v.V == cur.V) != (best.V == cur.V) {
		return v.V == cur.V
	}
	return v.Parts > best.Parts
}

// covers: a tag with one or two numbers is moved by its publisher to every
// release under it (v3 to v3.4.3, 3.4 to 3.4.7, 16-alpine to 16.6-alpine).
// A different suffix is another build line: 14-vectorchord0.4.3 does not
// move to 14-vectorchord0.5.0.
func covers(tag, v Version) bool {
	if tag.Parts >= 3 || tag.Pre != "" || !strings.EqualFold(tag.Suffix, v.Suffix) {
		return false
	}
	for i := 0; i < tag.Parts; i++ {
		if v.Nums[i] != tag.Nums[i] {
			return false
		}
	}
	return true
}

// MajorStarts returns, for every major a jump from current to `to` crosses,
// its first release (2.0.0 for 1.9 → 3.1), oldest first and without `to`:
// a major's breaking changes are in the notes of its first release, not in
// those of the newest one. In 0.x the second number is the major (Classify).
func MajorStarts(current upd.ImageRef, to string, tags []string) []string {
	cur, ok1 := Parse(current.Tag)
	dst, ok2 := Parse(to)
	if !ok1 || !ok2 {
		return nil
	}
	major := func(v Version) [2]int {
		if v.Nums[0] == 0 {
			return [2]int{0, v.Nums[1]}
		}
		return [2]int{v.Nums[0], 0}
	}
	less := func(a, b [2]int) bool { return a[0] < b[0] || a[0] == b[0] && a[1] < b[1] }
	lo, hi := major(cur), major(dst)
	first := map[[2]int]Version{}
	for _, t := range tags {
		v, ok := Parse(t)
		if !ok || v.Family != cur.Family || v.Pre != "" || v.Parts < min(cur.Parts, 3) {
			continue
		}
		k := major(v)
		if !less(lo, k) || less(hi, k) {
			continue
		}
		if f, seen := first[k]; !seen || Compare(v, f) < 0 {
			first[k] = v
		}
	}
	var vs []Version
	for _, v := range first {
		if v.Raw != to {
			vs = append(vs, v)
		}
	}
	sort.Slice(vs, func(i, j int) bool { return Compare(vs[i], vs[j]) < 0 })
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Raw
	}
	return out
}

// Select returns the tags the strategy allows that are newer than the
// current one, best first.
func Select(current upd.ImageRef, s upd.Strategy, tags []string) []string {
	switch s.Kind {
	case "pinned", "":
		return nil
	case "digest":
		if current.Tag == "" {
			return nil
		}
		return []string{current.Tag}
	case "semver":
		cur, ok := Parse(current.Tag)
		if !ok {
			return nil
		}
		cons := s.Constraint
		if cons == "" {
			cons = "^" + coreString(cur)
		}
		c, ok := ParseConstraint(cons)
		if !ok {
			return nil
		}
		var vs []Version
		for _, t := range tags {
			v, ok := Parse(t)
			if !ok || v.Family != cur.Family || (v.Pre != "" && cur.Pre == "") || v.Parts < min(cur.Parts, 3) {
				continue
			}
			if Compare(v, cur) <= 0 || !c.Allows(v) {
				continue
			}
			vs = append(vs, v)
		}
		return sortDesc(vs)
	case "pattern":
		re, err := regexp.Compile("^(?:" + s.Pattern + ")$")
		if err != nil {
			return nil
		}
		cur, curOK := Parse(current.Tag)
		var newer []Version
		var plain []string
		for _, t := range tags {
			if t == current.Tag || !re.MatchString(t) {
				continue
			}
			// A version is only compared with versions: one stray tag
			// («lts-alpine») ordered by text put «9.0» above «10.0».
			if v, ok := Parse(t); ok && curOK {
				if v.Family == cur.Family && Compare(v, cur) > 0 {
					newer = append(newer, v)
				}
			}
			plain = append(plain, t)
		}
		if curOK {
			return sortDesc(newer)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(plain)))
		var out []string
		for _, t := range plain {
			if t > current.Tag {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}

func sortDesc(vs []Version) []string {
	sort.SliceStable(vs, func(i, j int) bool { return Compare(vs[i], vs[j]) > 0 })
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if !slices.Contains(out, v.Raw) {
			out = append(out, v.Raw)
		}
	}
	return out
}

// AllowedWithoutApproval: whether a change of this size may be applied
// without a person, given the strategy (databases never above patch).
func AllowedWithoutApproval(s upd.Strategy, change string, isDB bool) bool {
	if s.Kind == "pinned" || s.Kind == "" || s.Auto == "none" || s.Auto == "" || change == "other" {
		return false
	}
	rc, ok1 := changeRank[change]
	ra, ok2 := changeRank[s.Auto]
	if !ok1 || !ok2 || rc > ra {
		return false
	}
	if isDB && rc > changeRank["patch"] {
		return false
	}
	return true
}

// Eligible: a release may be applied on its own once it is minAgeDays old.
// An unknown creation date is never eligible on its own.
func Eligible(created time.Time, minAgeDays int, now time.Time) (bool, time.Time) {
	if minAgeDays <= 0 {
		return true, created
	}
	if created.IsZero() {
		return false, time.Time{}
	}
	at := created.Add(time.Duration(minAgeDays) * 24 * time.Hour)
	return !now.Before(at), at
}
