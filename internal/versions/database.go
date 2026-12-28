package versions

import (
	"regexp"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// Engines whose data belongs to one major version.
const (
	Postgres = "PostgreSQL"
	MySQL    = "MySQL"
	MariaDB  = "MariaDB"
)

// engines: by exact name, because plenty of images only talk to a database
// (postgrest, mysqld-exporter).
var engines = map[string]string{
	"postgres": Postgres, "postgresql": Postgres, "postgis": Postgres, "pgvector": Postgres, "pgvecto-rs": Postgres,
	"timescaledb": Postgres, "timescaledb-ha": Postgres,
	"mysql": MySQL, "mysql-server": MySQL, "percona": MySQL, "percona-server": MySQL,
	"mariadb": MariaDB,
}

// ownVersion: images whose tag starts with the version of the extension.
var ownVersion = map[string]bool{"pgvector": true, "pgvecto-rs": true, "timescaledb": true, "timescaledb-ha": true}

var (
	pgTag  = regexp.MustCompile(`(?:^|[^a-z])pg(\d+)`)
	twoNum = regexp.MustCompile(`^(?:\d+:)?(\d+)\.(\d+)`)
	oneNum = regexp.MustCompile(`^(\d+)(?:\.(\d+))?`)
)

// Engine names the database engine of an image, "" when it isn't one of the
// three. The image config wins: an image with another name may be Postgres.
func Engine(repo string, mf upd.Manifest) string {
	switch {
	case mf.Env["PG_MAJOR"] != "" || mf.Labels["com.timescaledb.image.postgresql.version"] != "":
		return Postgres
	case mf.Env["MARIADB_VERSION"] != "":
		return MariaDB
	case mf.Env["MYSQL_MAJOR"] != "" || mf.Env["PS_VERSION"] != "":
		return MySQL
	}
	return engines[lastPart(repo)]
}

// TagSeries reads from the tag the version the data belongs to: 17 for
// Postgres, 8.4 for MySQL, 11.4 for MariaDB. "" when the tag doesn't tell.
func TagSeries(engine, repo, tag string) string {
	switch engine {
	case Postgres:
		if m := pgTag.FindStringSubmatch(strings.ToLower(tag)); m != nil {
			return m[1]
		}
		if engines[lastPart(repo)] != Postgres || ownVersion[lastPart(repo)] {
			return ""
		}
		return series(engine, strings.TrimPrefix(tag, "v"))
	case MySQL, MariaDB:
		if engines[lastPart(repo)] != engine {
			return ""
		}
		return series(engine, tag)
	}
	return ""
}

// ImageSeries reads the same from the image config.
func ImageSeries(engine, repo string, mf upd.Manifest) string {
	var says []string
	switch engine {
	case Postgres:
		says = []string{mf.Env["PG_MAJOR"], mf.Env["PG_VERSION"], mf.Labels["com.timescaledb.image.postgresql.version"]}
	case MySQL:
		says = []string{mf.Env["MYSQL_VERSION"], mf.Env["MYSQL_MAJOR"], mf.Env["PS_VERSION"]}
	case MariaDB:
		says = []string{mf.Env["MARIADB_VERSION"]}
	}
	if engines[lastPart(repo)] == engine && !ownVersion[lastPart(repo)] {
		says = append(says, mf.Labels["org.opencontainers.image.version"])
	}
	for _, v := range says {
		if s := series(engine, v); s != "" {
			return s
		}
	}
	return ""
}

func series(engine, v string) string {
	if engine != Postgres {
		if m := twoNum.FindStringSubmatch(v); m != nil {
			return m[1] + "." + m[2]
		}
		return ""
	}
	m := oneNum.FindStringSubmatch(v)
	switch {
	case m == nil:
		return ""
	case len(m[1]) > 1:
		return m[1]
	case m[2] == "":
		return "" // 9 alone: 9.5 and 9.6 are different majors
	}
	return m[1] + "." + m[2]
}
