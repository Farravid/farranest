package versions

import (
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

func TestNextStop(t *testing.T) {
	cloud := []string{"30.0.1-apache", "30.0.17-apache", "30.0.18-fpm", "31.0.9-apache", "31.0.14-apache", "32.0.0-apache", "32.0.3-apache", "33.0.0-rc1-apache"}
	lab := []string{"17.8.7-ce.0", "17.9.8-ce.0", "17.11.6-ce.0", "17.11.7-ce.0", "18.2.8-ce.0", "18.5.1-ce.0", "18.6.0-ce.0", "18.2.9-ee.0"}
	old := []string{"15.1.6-ce.0", "15.4.6-ce.0", "16.0.10-ce.0", "16.1.8-ce.0", "16.2.11-ce.0", "16.3.9-ce.0", "17.1.8-ce.0", "17.3.7-ce.0"}
	cases := []struct {
		name, repo string
		oneMajor   bool
		from, to   string
		tags       []string
		tag        string
		left       int
		missing    string
	}{
		{"nextcloud, latest of its own major first", "library/nextcloud", false, "30.0.1-apache", "32.0.3-apache", cloud, "30.0.17-apache", 1, ""},
		{"nextcloud, then the next major", "library/nextcloud", false, "30.0.17-apache", "32.0.3-apache", cloud, "31.0.14-apache", 0, ""},
		{"nextcloud, a tag that already moves to the latest", "library/nextcloud", false, "30-apache", "32.0.3-apache", cloud, "31.0.14-apache", 0, ""},
		{"nextcloud, next major at hand", "library/nextcloud", false, "31.0.14-apache", "32.0.3-apache", cloud, "", 0, ""},
		{"nextcloud, inside the major", "library/nextcloud", false, "30.0.1-apache", "30.0.17-apache", cloud, "", 0, ""},
		{"nextcloud, the stop is gone", "library/nextcloud", false, "30.0.17-apache", "32.0.3-apache", []string{"30.0.17-apache", "32.0.3-apache"}, "", 0, "31.x"},
		{"gitlab, named version", "gitlab/gitlab-ce", false, "17.8.7-ce.0", "18.6.0-ce.0", lab, "17.11.7-ce.0", 2, ""},
		{"gitlab, every x.2, x.5, x.8 and x.11 from 18", "gitlab/gitlab-ce", false, "17.11.7-ce.0", "18.6.0-ce.0", lab, "18.2.8-ce.0", 1, ""},
		{"gitlab, no stop between", "gitlab/gitlab-ce", false, "18.5.1-ce.0", "18.6.0-ce.0", lab, "", 0, ""},
		{"gitlab, the stop is gone", "gitlab/gitlab-ce", false, "17.5.1-ce.0", "17.9.8-ce.0", []string{"17.9.8-ce.0"}, "", 0, "17.8.x"},
		{"gitlab, 15.1 for several web nodes", "gitlab/gitlab-ce", false, "15.0.5-ce.0", "15.4.6-ce.0", old, "15.1.6-ce.0", 0, ""},
		{"gitlab, 16.0 for many users", "gitlab/gitlab-ce", false, "15.11.13-ce.0", "16.3.9-ce.0", old, "16.0.10-ce.0", 2, ""},
		{"gitlab, 16.1 for npm packages", "gitlab/gitlab-ce", false, "16.0.10-ce.0", "16.3.9-ce.0", old, "16.1.8-ce.0", 1, ""},
		{"gitlab, 16.2 for a long pipeline history", "gitlab/gitlab-ce", false, "16.1.8-ce.0", "16.3.9-ce.0", old, "16.2.11-ce.0", 0, ""},
		{"gitlab, 17.1 for a large table of messages", "gitlab/gitlab-ce", false, "16.11.10-ce.0", "17.3.7-ce.0", old, "17.1.8-ce.0", 0, ""},
		{"any image, without the tick", "acme/app", false, "1.2.3", "3.0.0", []string{"2.4.0", "3.0.0"}, "", 0, ""},
		{"any image, ticked", "acme/app", true, "1.2.3", "3.0.0", []string{"2.4.0", "2.5.1", "3.0.0"}, "2.5.1", 0, ""},
		{"going back", "library/nextcloud", false, "32.0.3-apache", "30.0.17-apache", cloud, "", 0, ""},
	}
	for _, c := range cases {
		s := NextStop(c.repo, c.oneMajor, c.from, c.to, c.tags)
		if c.tag == "" && c.missing == "" {
			if s != nil {
				t.Errorf("%s: %+v, want none", c.name, s)
			}
			continue
		}
		if s == nil || s.Tag != c.tag || s.Left != c.left || s.Missing != c.missing || s.Target != c.to || !strings.Contains(s.Text, c.tag+c.missing) {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
	if r := StopRule("gitlab/gitlab-ee"); r == nil || r.Kind != StopVersions || !strings.HasPrefix(r.Doc, "https://docs.gitlab.com/") {
		t.Errorf("gitlab rule: %+v", r)
	}
}

func TestImageVersion(t *testing.T) {
	oci := func(v string) upd.Manifest {
		return upd.Manifest{Labels: map[string]string{"org.opencontainers.image.version": v}}
	}
	for _, c := range []struct {
		repo string
		mf   upd.Manifest
		want string
	}{
		{"library/nextcloud", upd.Manifest{Env: map[string]string{"NEXTCLOUD_VERSION": "35.0.4"}}, "35.0.4"},
		{"linuxserver/nextcloud", oci("35.0.4-ls9"), "35.0.4-ls9"},
		{"gitlab/gitlab-ce", oci("24.04"), ""},
		{"acme/app", upd.Manifest{}, ""},
	} {
		if got := ImageVersion(c.repo, c.mf); got != c.want {
			t.Errorf("%s: %q, want %q", c.repo, got, c.want)
		}
	}
}

func TestDatabaseSeries(t *testing.T) {
	env := func(kv ...string) upd.Manifest {
		m := upd.Manifest{Env: map[string]string{}}
		for i := 0; i < len(kv); i += 2 {
			m.Env[kv[i]] = kv[i+1]
		}
		return m
	}
	for _, c := range []struct {
		repo, tag        string
		mf               upd.Manifest
		engine, tagS, ms string
	}{
		{"library/postgres", "17.2-alpine", env("PG_MAJOR", "17"), Postgres, "17", "17"},
		{"library/postgres", "latest", env("PG_MAJOR", "19"), Postgres, "", "19"},
		{"library/postgres", "9.6.24", env("PG_MAJOR", "9.6"), Postgres, "9.6", "9.6"},
		{"pgvector/pgvector", "pg17", upd.Manifest{}, Postgres, "17", ""},
		{"pgvector/pgvector", "0.8.1-pg17-trixie", upd.Manifest{}, Postgres, "17", ""},
		{"postgis/postgis", "17-3.5", upd.Manifest{}, Postgres, "17", ""},
		{"timescale/timescaledb", "2.17.0-pg16", upd.Manifest{}, Postgres, "16", ""},
		{"timescale/timescaledb", "2.17.0", env("PG_MAJOR", "16"), Postgres, "", "16"},
		{"timescale/timescaledb-ha", "latest", upd.Manifest{Labels: map[string]string{"com.timescaledb.image.postgresql.version": "17.12"}}, Postgres, "", "17"},
		{"immich-app/postgres", "14-vectorchord0.4.3-pgvectors0.2.0", upd.Manifest{}, Postgres, "14", ""},
		{"acme/homemade", "3.1", env("PG_MAJOR", "16"), Postgres, "", "16"},
		{"library/mysql", "8.4.3", env("MYSQL_MAJOR", "8.4", "MYSQL_VERSION", "8.4.13-1.el9"), MySQL, "8.4", "8.4"},
		{"library/mysql", "latest", env("MYSQL_MAJOR", "innovation", "MYSQL_VERSION", "26.10.0.1-1.el9"), MySQL, "", "26.10"},
		{"library/mariadb", "lts", env("MARIADB_VERSION", "1:12.3.4+maria~ubu2404"), MariaDB, "", "12.3"},
		{"library/mariadb", "11", upd.Manifest{}, MariaDB, "", ""},
		{"postgrest/postgrest", "v12.2.0", upd.Manifest{}, "", "", ""},
		{"prom/mysqld-exporter", "v0.15.1", upd.Manifest{}, "", "", ""},
	} {
		e := Engine(c.repo, c.mf)
		if e != c.engine || TagSeries(e, c.repo, c.tag) != c.tagS || ImageSeries(e, c.repo, c.mf) != c.ms {
			t.Errorf("%s:%s → %q tag %q image %q", c.repo, c.tag, e, TagSeries(e, c.repo, c.tag), ImageSeries(e, c.repo, c.mf))
		}
	}
}
