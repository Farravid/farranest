package versions

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

func ref(t *testing.T, s string) upd.ImageRef {
	t.Helper()
	r, err := upd.ParseImageRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInfer(t *testing.T) {
	d := "@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []struct {
		image  string
		labels map[string]string
		kind   string
		cons   string
		source string
	}{
		{"jellyfin/jellyfin:latest", nil, "digest", "", "inferred"},
		{"nginx:stable", nil, "digest", "", "inferred"},
		{"postgres:16", nil, "digest", "", "inferred"},
		{"postgres:16-alpine", nil, "digest", "", "inferred"},
		{"postgres:16.4", nil, "semver", "~16.4", "inferred"},
		{"ghcr.io/immich-app/immich-server:v2.2.3", nil, "semver", "^2.2.3", "inferred"},
		{"redis:7.2" + d, nil, "pinned", "", "inferred"},
		{"lscr.io/linuxserver/sonarr:4.0.16", nil, "semver", "^4.0.16", "inferred"},
		{"foo/bar:release-2024-03", nil, "pinned", "", "inferred"},
		{"foo/bar:1.4.2", map[string]string{"farranest.update.strategy": "pinned"}, "pinned", "", "label"},
		{"foo/bar:latest", map[string]string{"farranest.update.pattern": `\d+\.\d+-alpine`}, "pattern", "", "label"},
		{"foo/bar:1.4.2", map[string]string{"farranest.update.constraint": "~1.4"}, "semver", "~1.4", "label"},
	}
	for _, c := range cases {
		s := Infer(ref(t, c.image), c.labels)
		if s.Kind != c.kind || s.Constraint != c.cons || s.Source != c.source || s.Reason == "" {
			t.Errorf("%s %v → %+v", c.image, c.labels, s)
		}
	}
	s := Infer(ref(t, "foo/bar:1.0.0"), map[string]string{"farranest.update.auto": "minor", "farranest.update.min-age": "7"})
	if s.Auto != "minor" || s.MinAgeDays != 7 {
		t.Errorf("labels auto/min-age: %+v", s)
	}
	if s := Infer(ref(t, "foo/bar:1.0.0"), nil); s.Auto != "patch" || s.MinAgeDays != 3 {
		t.Errorf("defaults: %+v", s)
	}
}

func TestIsDatabase(t *testing.T) {
	for _, r := range []string{"library/postgres", "library/mariadb", "bitnami/redis", "ghcr.io/immich-app/postgres", "library/mongo", "valkey/valkey", "tensorchord/pgvecto-rs",
		"getmeili/meilisearch", "qdrant/qdrant", "typesense/typesense", "semitechnologies/weaviate", "milvusdb/milvus"} {
		if !IsDatabase(r) {
			t.Errorf("%s should be a database", r)
		}
	}
	for _, r := range []string{"jellyfin/jellyfin", "immich-app/immich-server", "library/nginx", "linuxserver/sonarr"} {
		if IsDatabase(r) {
			t.Errorf("%s is not a database", r)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := [][3]string{
		{"1.2.3", "1.2.3", "digest"},
		{"1.2.3", "1.2.4", "patch"},
		{"v1.2.3", "1.3.0", "minor"},
		{"1.2.3", "2.0.0", "major"},
		{"16.4-alpine", "16.5-alpine", "minor"},
		{"16.4-alpine", "16.5", "other"},
		{"latest", "1.2.3", "other"},
		{"4.0.16.2944-ls300", "4.0.16.2950-ls301", "patch"},
		// In 0.x the second number is the breaking one (semver §4).
		{"0.6.1", "0.8.2", "major"},
		{"0.6.1", "0.6.3", "patch"},
		{"0.6.1", "1.0.0", "major"},
	}
	for _, c := range cases {
		if got := Classify(c[0], c[1]); got != c[2] {
			t.Errorf("%s→%s = %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

func TestConstraints(t *testing.T) {
	cases := []struct {
		cons string
		in   []string
		out  []string
	}{
		{"^1.2.3", []string{"1.2.3", "1.9.0", "1.2.4"}, []string{"2.0.0", "1.2.2"}},
		{"^0.2.3", []string{"0.2.9"}, []string{"0.3.0"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.4"}},
		{"~1.2.3", []string{"1.2.9"}, []string{"1.3.0", "1.2.2"}},
		{"~1", []string{"1.9.9"}, []string{"2.0.0"}},
		{">=1.2 <2", []string{"1.2.0", "1.99.0"}, []string{"2.0.0", "1.1.9"}},
		{"1.2.x", []string{"1.2.0", "1.2.77"}, []string{"1.3.0"}},
		{"1.x || >=3.1", []string{"1.5.0", "3.1.0", "9.0.0"}, []string{"2.0.0", "3.0.9"}},
		{"1.2 - 1.4", []string{"1.2.0", "1.4.9"}, []string{"1.5.0"}},
		{">1.2", []string{"1.3.0"}, []string{"1.2.9"}},
		{"<=1.2", []string{"1.2.9"}, []string{"1.3.0"}},
		{"*", []string{"0.0.1", "99.0.0"}, nil},
	}
	for _, c := range cases {
		k, ok := ParseConstraint(c.cons)
		if !ok {
			t.Fatalf("parse %q", c.cons)
		}
		for _, v := range c.in {
			pv, _ := Parse(v)
			if !k.Allows(pv) {
				t.Errorf("%s should allow %s", c.cons, v)
			}
		}
		for _, v := range c.out {
			pv, _ := Parse(v)
			if k.Allows(pv) {
				t.Errorf("%s should not allow %s", c.cons, v)
			}
		}
	}
	for _, bad := range []string{"^foo", ">=a.b", "1.2.3.4.5"} {
		if _, ok := ParseConstraint(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestSelect(t *testing.T) {
	tags := []string{"1.2.3", "1.2.4", "1.3.0", "2.0.0", "1.3.1-rc.1", "1.3.0-alpine", "1.4.0-alpine", "latest", "1.2"}
	sem := upd.Strategy{Kind: "semver", Constraint: "^1.2.3"}
	if got := Select(ref(t, "app:1.2.3"), sem, tags); !reflect.DeepEqual(got, []string{"1.3.0", "1.2.4"}) {
		t.Errorf("semver ^: %v", got)
	}
	sem.Constraint = "~1.2.3"
	if got := Select(ref(t, "app:1.2.3"), sem, tags); !reflect.DeepEqual(got, []string{"1.2.4"}) {
		t.Errorf("semver ~: %v", got)
	}
	// Suffix family stays: -alpine only looks at -alpine.
	if got := Select(ref(t, "app:1.3.0-alpine"), upd.Strategy{Kind: "semver"}, tags); !reflect.DeepEqual(got, []string{"1.4.0-alpine"}) {
		t.Errorf("family: %v", got)
	}
	// Prereleases only when already on one.
	if got := Select(ref(t, "app:1.3.1-rc.0"), upd.Strategy{Kind: "semver", Constraint: "^1.3"}, tags); !reflect.DeepEqual(got, []string{"1.3.1-rc.1"}) {
		t.Errorf("prerelease: %v", got)
	}
	// Empty constraint = ^current.
	if got := Select(ref(t, "app:v1.2.4"), upd.Strategy{Kind: "semver"}, []string{"v1.2.5", "v2.0.0"}); !reflect.DeepEqual(got, []string{"v1.2.5"}) {
		t.Errorf("default constraint: %v", got)
	}
	pat := upd.Strategy{Kind: "pattern", Pattern: `\d+\.\d+\.\d+-alpine`}
	if got := Select(ref(t, "app:1.3.0-alpine"), pat, tags); !reflect.DeepEqual(got, []string{"1.4.0-alpine"}) {
		t.Errorf("pattern: %v", got)
	}
	if got := Select(ref(t, "app:latest"), upd.Strategy{Kind: "digest"}, tags); !reflect.DeepEqual(got, []string{"latest"}) {
		t.Errorf("digest: %v", got)
	}
	if got := Select(ref(t, "app:1.2.3"), upd.Strategy{Kind: "pinned"}, tags); got != nil {
		t.Errorf("pinned: %v", got)
	}
	// A matching tag that isn't a version doesn't turn the rest into text order.
	alpine := upd.Strategy{Kind: "pattern", Pattern: `.*-alpine`}
	if got := Select(ref(t, "app:9.0-alpine"), alpine, []string{"9.0-alpine", "10.0-alpine", "lts-alpine"}); !reflect.DeepEqual(got, []string{"10.0-alpine"}) {
		t.Errorf("pattern with a stray tag: %v", got)
	}
	lexical := upd.Strategy{Kind: "pattern", Pattern: `release-\d{4}-\d{2}`}
	if got := Select(ref(t, "app:release-2024-03"), lexical, []string{"release-2024-01", "release-2024-07", "release-2025-02", "other"}); !reflect.DeepEqual(got, []string{"release-2025-02", "release-2024-07"}) {
		t.Errorf("lexical pattern: %v", got)
	}
}

// A tag with a word before the version was ordered by text, where 1.9 goes
// after 1.10: approving the «update» went back a version.
func TestSelectPatternWithPrefix(t *testing.T) {
	cases := []struct {
		name, current, pattern string
		tags, want             []string
	}{
		{"no downgrade", "cpu-1.10.1", `cpu-\d+\.\d+\.\d+`, []string{"cpu-1.9.4", "cpu-1.10.0", "cpu-1.10.1"}, nil},
		{"numeric order", "cpu-1.9.4", `cpu-\d+\.\d+\.\d+`, []string{"cpu-1.9.5", "cpu-1.10.1", "cpu-1.10.0", "cpu-1.8.9"}, []string{"cpu-1.10.1", "cpu-1.10.0", "cpu-1.9.5"}},
		{"another prefix is another build", "cpu-1.10.1", `.+`, []string{"cuda-1.11.0", "1.12.0", "cpu-1.10.2"}, []string{"cpu-1.10.2"}},
		{"another suffix is another build", "cpu-1.10.1-slim", `.+`, []string{"cpu-1.11.0", "cpu-1.11.0-slim"}, []string{"cpu-1.11.0-slim"}},
		{"v after the prefix", "app-v1.10.0", `app-v.+`, []string{"app-v1.9.0", "app-v1.11.0"}, []string{"app-v1.11.0"}},
		{"build counter", "b999", `b\d+`, []string{"b1000", "b998"}, []string{"b1000"}},
		{"timestamp", "RELEASE.2024-09-22T00-33-43Z", `RELEASE\..+Z`, []string{"RELEASE.2024-08-29T01-40-52Z", "RELEASE.2024-10-02T17-50-41Z"}, []string{"RELEASE.2024-10-02T17-50-41Z"}},
		{"long timestamp", "main-1727000000", `main-\d+`, []string{"main-1726000000", "main-1727900000"}, []string{"main-1727900000"}},
		{"bare timestamp", "20240922153000", `\d+`, []string{"20240822153000", "20241022153000"}, []string{"20241022153000"}},
		{"java 8", "8u392-b08-jre", `8u\d+-b\d+-jre`, []string{"8u382-b05-jre", "8u402-b06-jre"}, []string{"8u402-b06-jre"}},
		{"architecture in front", "arm64v8-5.9.0-ls300", `arm64v8-.+`, []string{"arm64v8-5.8.1-ls299", "arm64v8-5.10.0-ls1"}, []string{"arm64v8-5.10.0-ls1"}},
		{"commit hash behind", "version-1.40.2.8395-c67dce28e", `version-.+`, []string{"version-1.41.0.8992-8463ad060", "version-1.9.0.1-fffffff9a"}, []string{"version-1.41.0.8992-8463ad060"}},
		{"date and hash", "main-20240922-abc1234", `main-.+`, []string{"main-20241022-def5678", "main-20240801-fff9999"}, []string{"main-20241022-def5678"}},
		{"only a hash", "main-1a2b3c4", `main-.+`, []string{"main-9f8e7d6"}, nil},
		{"number in the build name", "cu121-1.10.1", `cu\d+-.+`, []string{"cu124-1.9.4", "cu124-1.11.0", "cu121-1.10.2"}, []string{"cu121-1.10.2"}},
		{"second version goes down", "py3.10-2.0.1", `py.+`, []string{"py3.11-1.9.0", "py3.11-2.0.1"}, []string{"py3.11-2.0.1"}},
		{"a date is not a version", "cpu-1.10.1", `cpu-.+`, []string{"cpu-20230101", "cpu-1.11", "cpu-1.11.0-rc1"}, nil},
		{"no version, no order", "bookworm", `[a-z]+`, []string{"bullseye", "trixie"}, nil},
	}
	for _, c := range cases {
		if got := Select(ref(t, "x/y:"+c.current), upd.Strategy{Kind: "pattern", Pattern: c.pattern}, c.tags); !slices.Equal(got, c.want) {
			t.Errorf("%s: %s → %v, want %v", c.name, c.current, got, c.want)
		}
	}
}

func TestAllowedWithoutApproval(t *testing.T) {
	s := upd.Strategy{Kind: "semver", Auto: "patch"}
	cases := []struct {
		s      upd.Strategy
		change string
		db     bool
		want   bool
	}{
		{s, "digest", false, true},
		{s, "patch", false, true},
		{s, "minor", false, false},
		{upd.Strategy{Kind: "semver", Auto: "major"}, "major", false, true},
		{upd.Strategy{Kind: "semver", Auto: "major"}, "minor", true, false},
		{upd.Strategy{Kind: "semver", Auto: "major"}, "patch", true, true},
		{upd.Strategy{Kind: "semver", Auto: "none"}, "digest", false, false},
		{upd.Strategy{Kind: "pinned", Auto: "major"}, "patch", false, false},
		{upd.Strategy{Kind: "pattern", Auto: "major"}, "other", false, false},
	}
	for i, c := range cases {
		if got := AllowedWithoutApproval(c.s, c.change, c.db); got != c.want {
			t.Errorf("case %d: %+v %s db=%v → %v", i, c.s, c.change, c.db, got)
		}
	}
}

func TestEligible(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	if ok, at := Eligible(now.Add(-4*24*time.Hour), 3, now); !ok || !at.Equal(now.Add(-24*time.Hour)) {
		t.Errorf("4 days old with 3 min: %v %v", ok, at)
	}
	if ok, at := Eligible(now.Add(-time.Hour), 3, now); ok || !at.Equal(now.Add(71*time.Hour)) {
		t.Errorf("1 h old: %v %v", ok, at)
	}
	if ok, _ := Eligible(time.Time{}, 3, now); ok {
		t.Error("unknown date must not be eligible")
	}
	if ok, _ := Eligible(time.Time{}, 0, now); !ok {
		t.Error("min age 0 is always eligible")
	}
}

// Labels as a homelab coming from WUD has them.
func TestInferWUD(t *testing.T) {
	cases := []struct {
		image   string
		labels  map[string]string
		kind    string
		pattern string
		auto    string
	}{
		{"lscr.io/linuxserver/prowlarr:1.30.2.4939-ls104", map[string]string{
			"wud.tag.include":     `^1\.\d+\.\d+\.\d+-ls\d+$`,
			"wud.tag.transform":   `^(\d+\.\d+\.\d+)\.(\d+)-ls(\d+)$ => $1-$2.$3`,
			"wud.trigger.include": "dockercompose.auto"}, "pattern", `\d+\.\d+\.\d+\.\d+-ls\d+`, "major"},
		{"ghcr.io/home-assistant/home-assistant:2026.10.4", map[string]string{
			"wud.tag.include": `^\d{4}\.\d+\.\d+$`, "wud.trigger.include": "dockercompose.auto:patch"}, "pattern", `\d{4}\.\d+\.\d+`, "patch"},
		{"ghcr.io/immich-app/immich-server:v3", map[string]string{
			"wud.tag.include": `^v3$`, "wud.trigger.include": "dockercompose.auto"}, "digest", "", "major"},
		{"redis:7.4-alpine", map[string]string{
			"wud.tag.include": `^7\.4-alpine$`, "wud.trigger.include": "dockercompose.auto"}, "digest", "", "major"},
		// A range without a trigger: WUD only told, it never updated.
		{"traefik:v3.3.4", map[string]string{"wud.tag.include": `^v3\.\d+\.\d+$`}, "pattern", `v\d+\.\d+\.\d+`, "none"},
		{"vaultwarden/server:1.33.2", map[string]string{"wud.watch": "false"}, "pinned", "", "none"},
		// farranest.update.* wins over WUD.
		{"louislam/uptime-kuma:2.0.2", map[string]string{"wud.tag.include": `^2\.\d+\.\d+$`, "farranest.update.auto": "minor"}, "pattern", `\d+\.\d+\.\d+`, "minor"},
		// The range keeps the tag's shape and drops its version cap.
		{"lscr.io/linuxserver/qbittorrent:5.3.0_v2.1.2-ls488", map[string]string{"wud.tag.include": `^5\.\d+\.\d+_v2\.\d+\.\d+-ls\d+$`}, "pattern", `\d+\.\d+\.\d+_v2\.\d+\.\d+-ls\d+`, "none"},
		{"ghcr.io/example/dns-sync:v0.9.2", map[string]string{"wud.tag.include": `^v0\.9\.\d+$`}, "pattern", `v\d+\.\d+\.\d+`, "none"},
		{"collabora/code:26.04.2.1.1", map[string]string{"wud.tag.include": `^26\.04\.\d+\.\d+\.\d+$`}, "pattern", `\d+\.\d+\.\d+\.\d+\.\d+`, "none"},
		// A database keeps its range; what Nextcloud can jump is for its stops.
		{"mariadb:11.4.5", map[string]string{"wud.tag.include": `^11\.\d+\.\d+$`}, "pattern", `11\.\d+\.\d+`, "none"},
		{"docker.io/library/nextcloud:35.0.1-apache", map[string]string{"wud.tag.include": `^35\.\d+\.\d+-apache$`}, "pattern", `\d+\.\d+\.\d+-apache`, "none"},
	}
	for _, c := range cases {
		s := Infer(ref(t, c.image), c.labels)
		if s.Kind != c.kind || s.Pattern != c.pattern || s.Auto != c.auto || s.Source != "label" || s.Reason == "" {
			t.Errorf("%s %v → %+v", c.image, c.labels, s)
		}
	}
	if s := Infer(ref(t, "acme/widget:0.6.1"), nil); s.Source != "inferred" {
		t.Errorf("no WUD labels: %+v", s)
	}
}

// linuxserver tags whose build counter isn't the first number of the suffix.
func TestSelectSuffixNumbers(t *testing.T) {
	cases := []struct {
		current, pattern, want string
		tags                   []string
	}{
		{"5.3.0_v2.1.2-ls487", `5\.\d+\.\d+_v2\.\d+\.\d+-ls\d+`, "5.3.0_v2.1.2-ls488",
			[]string{"5.3.0_v2.1.2-ls486", "5.3.0_v2.1.2-ls487", "5.3.0_v2.1.2-ls488"}},
		{"12.4ubu2604-ls59", `12\.\d+ubu\d+-ls\d+`, "12.4ubu2604-ls60",
			[]string{"12.4ubu2604-ls58", "12.4ubu2604-ls60", "12.4ubu2510-ls99"}},
		{"v1.6.2-ls99", `v1\.\d+\.\d+-ls\d+`, "v1.6.2-ls100", []string{"v1.6.2-ls100", "v1.6.2-ls98"}},
	}
	for _, c := range cases {
		got := Select(ref(t, "x/y:"+c.current), upd.Strategy{Kind: "pattern", Pattern: c.pattern}, c.tags)
		if len(got) == 0 || got[0] != c.want {
			t.Errorf("%s → %v, want %s first", c.current, got, c.want)
		}
	}
}

// Newest is what exists past the strategy: Farranest says so even when its rule
// keeps it from offering it (0.6.1 with 0.8.2 out).
func TestNewest(t *testing.T) {
	cases := []struct {
		cur  string
		tags []string
		want string
	}{
		{"0.6.1", []string{"latest", "0.6", "0.6.1", "0.6.3", "0.7.0", "0.8", "0.8.2", "0.9.0-rc1"}, "0.8.2"},
		{"16.4-alpine", []string{"16.6-alpine", "17.0", "17.2-alpine"}, "17.2-alpine"},
		{"1.2.3", []string{"1.2.3", "1.0.0"}, ""},
		{"latest", []string{"1.0.0"}, ""},
		// A tag with one or two numbers already moves to the releases under
		// it: only what it does not reach is newer.
		{"v3", []string{"latest", "v3", "v3.4", "v3.4.3", "v4", "v4.0.0", "v4.0.1-rc1"}, "v4.0.0"},
		{"v3", []string{"v4.0.0", "v4"}, "v4.0.0"},
		{"v3", []string{"v3", "v3.4", "v3.4.3"}, ""},
		{"9", []string{"9", "9.1", "9.1.2", "10", "10.0.1"}, "10.0.1"},
		{"3.4", []string{"3.4.7", "3.5", "3.5.0"}, "3.5.0"},
		{"3.4", []string{"3.4", "3.4.7"}, ""},
		{"16-alpine", []string{"16.6-alpine", "16.6"}, ""},
		{"14-vectorchord0.4.3-pgvectors0.2.0", []string{"14.17-vectorchord0.4.3-pgvectors0.2.0"}, ""},
		{"14-vectorchord0.4.3-pgvectors0.2.0", []string{"14.17-vectorchord0.4.3-pgvectors0.2.0", "14-vectorchord0.5.0-pgvectors0.2.0"}, "14-vectorchord0.5.0-pgvectors0.2.0"},
		{"14-vectorchord0.4.3-pgvectors0.2.0", []string{"14-vectorchord0.5.0-pgvectors0.2.0", "15-vectorchord0.4.3-pgvectors0.2.0", "16-vectorchord0.5.3"}, "15-vectorchord0.4.3-pgvectors0.2.0"},
		// A year or a build date is not a major: alpine:3 has 20240923
		// snapshots next to 3.21.
		{"3", []string{"3.12.1", "3.13.0", "4", "2024"}, "4"},
		{"3", []string{"3.20.3", "3.21", "3.21.0", "20240923", "20250108", "edge"}, ""},
		{"2026.11", []string{"2026.12.1", "20240923"}, "2026.12.1"},
		{"16", []string{"16.6", "17", "17.2", "2024"}, "17.2"},
		{"9", []string{"9.0.1", "10"}, "10"},
		// Same version, two spellings: the one written like the current tag.
		{"v3", []string{"4.0.0", "v4.0.0"}, "v4.0.0"},
		{"3", []string{"v4.0.0", "4.0.0"}, "4.0.0"},
	}
	for _, c := range cases {
		if got := Newest(upd.ImageRef{Tag: c.cur}, c.tags); got != c.want {
			t.Errorf("%s in %v = %q, want %q", c.cur, c.tags, got, c.want)
		}
	}
}

func TestMajorStarts(t *testing.T) {
	cases := []struct {
		cur, to string
		tags    []string
		want    []string
	}{
		{"1.9.2", "3.1.0", []string{"1.9.2", "2.0.1", "2.0.0", "2.1.0", "3.0.0-rc1", "3.0.0", "3.1.0", "4.0.0"}, []string{"2.0.0", "3.0.0"}},
		{"1.9.2", "2.0.0", []string{"2.0.0", "2.1.0"}, []string{}},
		{"0.6.1", "0.8.2", []string{"0.7.0", "0.7.1", "0.8.0", "0.8.2"}, []string{"0.7.0", "0.8.0"}},
		{"16-alpine", "18-alpine", []string{"17-alpine", "17", "18-alpine"}, []string{"17-alpine"}},
	}
	for _, c := range cases {
		got := MajorStarts(upd.ImageRef{Tag: c.cur}, c.to, c.tags)
		if got == nil {
			got = []string{}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s → %s: %v, want %v", c.cur, c.to, got, c.want)
		}
	}
}

func TestInferZeroXSaysWhatItAccepts(t *testing.T) {
	s := Infer(upd.ImageRef{Repository: "acme/widget", Tag: "0.6.1"}, nil)
	if s.Constraint != "^0.6.1" || !strings.Contains(s.Reason, "0.6.x") {
		t.Fatalf("%+v", s)
	}
}

func TestSelectOpenedWUDRange(t *testing.T) {
	cases := []struct {
		image, include string
		tags           []string
		want           string
	}{
		{"nextcloud:35.0.1-apache", `^35\.\d+\.\d+-apache$`,
			[]string{"35.0.2-apache", "36.0.1-apache", "37.0.0-apache", "36.0.2-fpm", "36.0.2"}, "37.0.0-apache,36.0.1-apache,35.0.2-apache"},
		{"n8nio/n8n:2.41.6", `^2\.\d+\.\d+$`, []string{"2.50.6", "3.5.1", "3.6.0-beta.1", "next"}, "3.5.1,2.50.6"},
		{"getmeili/meilisearch:v1.41.0", `^v1\.\d+\.\d+$`, []string{"v1.59.0", "v2.0.0"}, "v1.59.0"},
	}
	for _, c := range cases {
		r := ref(t, c.image)
		got := strings.Join(Select(r, Infer(r, map[string]string{"wud.tag.include": c.include}), c.tags), ",")
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.image, got, c.want)
		}
	}
}
