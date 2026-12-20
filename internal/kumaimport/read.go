package kumaimport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotKuma = errors.New("not_kuma")
	// ErrTooOld: a Kuma 1.x database; Kuma 2 migrates it when it opens it.
	ErrTooOld = errors.New("kuma_too_old")
)

// Read loads what the importer needs from a kuma.db at path. The file is
// untrusted: the caller passes its own copy, opened read-only and immutable
// (nothing is written next to it) with the schema untrusted, and only named
// columns of named tables are read.
func Read(ctx context.Context, path string) (*Kuma, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 16)
	_, err = io.ReadFull(f, head)
	f.Close()
	if err != nil || !bytes.Equal(head, []byte("SQLite format 3\x00")) {
		return nil, ErrNotKuma
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?mode=ro&immutable=1&_pragma=trusted_schema(0)&_pragma=cell_size_check(1)&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	r := reader{ctx: ctx, db: db, cols: map[string]map[string]bool{}}
	if err := r.load(); err != nil {
		return nil, err
	}
	if !r.has("monitor", "id") || !r.has("notification", "config") {
		return nil, ErrNotKuma
	}
	// knex_migrations (and the 2.0 columns) only exist from Kuma 2 on.
	if !r.has("knex_migrations", "name") {
		return nil, ErrTooOld
	}
	return r.kuma()
}

type row map[string]any

func (r row) s(k string) string {
	switch v := r[k].(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case time.Time:
		// The driver parses DATETIME columns; Kuma stores wall-clock text.
		return v.Format("2006-01-02 15:04:05")
	}
	return ""
}

func (r row) i(k string) int64 {
	switch v := r[k].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}

// n reads an int field. A value outside 32 bits (a corrupt or hand-edited
// database) reads as 0 rather than wrapping where int is 32 bits.
func (r row) n(k string) int {
	v := r.i(k)
	if v > math.MaxInt32 || v < math.MinInt32 {
		return 0
	}
	return int(v)
}

func (r row) f(k string) float64 {
	switch v := r[k].(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	case string:
		n, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return n
	}
	return 0
}

func (r row) b(k string) bool { return r.i(k) != 0 || r.s(k) == "true" }

type reader struct {
	ctx  context.Context
	db   *sql.DB
	cols map[string]map[string]bool // real tables only, not views
}

func (r *reader) load() error {
	rows, err := r.db.QueryContext(r.ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return ErrNotKuma
	}
	var tables []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	if rows.Err() != nil {
		return ErrNotKuma
	}
	for _, t := range tables {
		rows, err := r.db.QueryContext(r.ctx, `SELECT name FROM pragma_table_info(?)`, t)
		if err != nil {
			return ErrNotKuma
		}
		r.cols[t] = map[string]bool{}
		for rows.Next() {
			var c string
			rows.Scan(&c)
			r.cols[t][c] = true
		}
		rows.Close()
	}
	return nil
}

func (r *reader) has(table, col string) bool { return r.cols[table][col] }

// rows selects the wanted columns that exist in table (columns came and went
// across 2.x releases); a missing one reads as empty.
func (r *reader) rows(table string, want ...string) ([]row, error) {
	if r.cols[table] == nil {
		return nil, nil
	}
	var cols []string
	for _, c := range want {
		if r.cols[table][c] {
			cols = append(cols, `"`+c+`"`)
		}
	}
	if len(cols) == 0 {
		return nil, nil
	}
	rs, err := r.db.QueryContext(r.ctx, fmt.Sprintf(`SELECT %s FROM "%s"`, strings.Join(cols, ","), table))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	names, _ := rs.Columns()
	var out []row
	for rs.Next() {
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := row{}
		for i, n := range names {
			m[n] = vals[i]
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

func (r *reader) kuma() (*Kuma, error) {
	k := &Kuma{}
	mons, err := r.rows("monitor", "id", "name", "type", "active", "parent", "interval", "retry_interval", "maxretries", "timeout",
		"upside_down", "url", "method", "body", "headers", "auth_method", "basic_auth_user", "basic_auth_pass", "bearer_token", "http_body_encoding", "tls_cert", "proxy_id",
		"accepted_statuscodes_json", "ignore_tls", "keyword", "invert_keyword", "json_path", "json_path_operator", "expected_value",
		"hostname", "port", "dns_resolve_type", "dns_resolve_server", "docker_container", "docker_host", "push_token")
	if err != nil {
		return nil, err
	}
	hosts := map[int64]string{}
	hs, err := r.rows("docker_host", "id", "name")
	if err != nil {
		return nil, err
	}
	for _, h := range hs {
		hosts[h.i("id")] = h.s("name")
	}
	tagNames := map[int64]string{}
	ts, err := r.rows("tag", "id", "name")
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		tagNames[t.i("id")] = t.s("name")
	}
	tags := map[int64][]Tag{}
	mts, err := r.rows("monitor_tag", "monitor_id", "tag_id", "value")
	if err != nil {
		return nil, err
	}
	for _, t := range mts {
		if n, ok := tagNames[t.i("tag_id")]; ok {
			tags[t.i("monitor_id")] = append(tags[t.i("monitor_id")], Tag{n, t.s("value")})
		}
	}
	links := map[int64][]int64{}
	mns, err := r.rows("monitor_notification", "monitor_id", "notification_id")
	if err != nil {
		return nil, err
	}
	for _, l := range mns {
		links[l.i("monitor_id")] = append(links[l.i("monitor_id")], l.i("notification_id"))
	}
	for _, m := range mons {
		id := m.i("id")
		mon := Monitor{
			ID: id, Name: m.s("name"), Type: m.s("type"), Active: m.b("active"), Parent: m.i("parent"),
			Interval: m.n("interval"), RetryInterval: m.n("retry_interval"), MaxRetries: m.n("maxretries"), Timeout: m.f("timeout"),
			UpsideDown: m.b("upside_down"), URL: m.s("url"), Method: m.s("method"), Body: m.s("body"), Headers: m.s("headers"),
			AuthMethod: m.s("auth_method"), BasicAuthUser: m.s("basic_auth_user"), BasicAuthPass: m.s("basic_auth_pass"), BearerToken: m.s("bearer_token"), BodyEncoding: m.s("http_body_encoding"), TLSCert: m.s("tls_cert"), ProxyID: m.i("proxy_id"),
			AcceptedStatus: m.s("accepted_statuscodes_json"), IgnoreTLS: m.b("ignore_tls"),
			Keyword: m.s("keyword"), InvertKeyword: m.b("invert_keyword"),
			JSONPath: m.s("json_path"), JSONOperator: m.s("json_path_operator"), ExpectedValue: m.s("expected_value"),
			Hostname: m.s("hostname"), Port: m.n("port"), DNSType: m.s("dns_resolve_type"), DNSServer: m.s("dns_resolve_server"),
			DockerContainer: m.s("docker_container"), PushToken: m.s("push_token"),
			Tags: tags[id], NotificationIDs: links[id],
		}
		if h := m.i("docker_host"); h != 0 {
			mon.DockerHost = hosts[h]
		}
		k.Monitors = append(k.Monitors, mon)
	}

	ns, err := r.rows("notification", "id", "name", "active", "config")
	if err != nil {
		return nil, err
	}
	for _, n := range ns {
		cfg := map[string]any{}
		json.Unmarshal([]byte(n.s("config")), &cfg)
		k.Notifications = append(k.Notifications, Notification{ID: n.i("id"), Name: n.s("name"), Active: n.b("active"), Config: cfg})
	}

	mms := map[int64][]int64{}
	mm, err := r.rows("monitor_maintenance", "monitor_id", "maintenance_id")
	if err != nil {
		return nil, err
	}
	for _, l := range mm {
		mms[l.i("maintenance_id")] = append(mms[l.i("maintenance_id")], l.i("monitor_id"))
	}
	mts2, err := r.rows("maintenance", "id", "title", "active", "strategy", "start_date", "end_date", "start_time", "end_time", "weekdays", "interval_day", "timezone")
	if err != nil {
		return nil, err
	}
	for _, m := range mts2 {
		var wd []int
		json.Unmarshal([]byte(m.s("weekdays")), &wd)
		k.Maintenance = append(k.Maintenance, Maintenance{
			ID: m.i("id"), Title: m.s("title"), Strategy: m.s("strategy"), Active: m.b("active"),
			StartDate: m.s("start_date"), EndDate: m.s("end_date"), StartTime: m.s("start_time"), EndTime: m.s("end_time"),
			Weekdays: wd, IntervalDay: m.n("interval_day"), Timezone: m.s("timezone"), MonitorIDs: mms[m.i("id")],
		})
	}
	return k, nil
}
