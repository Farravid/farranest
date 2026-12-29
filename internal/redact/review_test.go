package redact

import (
	"strings"
	"testing"
	"time"
)

const esc = "\x1b"

// Each case is one a review found in the clear. keep must stay readable.
func TestTextHidesWhatReviewsFound(t *testing.T) {
	for _, c := range []struct{ in, keep string }{
		{`mysqladmin ping -h localhost -uroot -phunter22`, "-h localhost"},
		{`sh -c "mysqladmin ping -phunter22"`, "ping"},
		{`tini -- redis-cli -a hunter22 ping`, "ping"},
		{`test: ["CMD", "redis-cli", "-a", "hunter22", "ping"]`, "ping"},
		{`test: ["CMD", "mysqladmin", "-phunter22", "ping"]`, "ping"},
		{`test: ["CMD-SHELL", "redis-cli -a 'hunter22 hunter23' ping"]`, "ping"},
		{`mongosh -u root -p hunter22 --eval ping`, "ping"},
		{`{"headers":{"Authorization":["Basic hunter22"],"Accept":["ok"]}}`, `"Accept":["ok"]`},
		{`{"Cookie":["a=hunter22","b=hunter23"],"n":1}`, `"n":1`},
		{`{"X-Api-Key":["hunter22"],"n":1}`, `"n":1`},
		{`header Cookie: a="hunter22"; b=hunter23`, "header"},
		{`proxy_set_header Authorization "Basic hunter22";`, "proxy_set_header"},
		{`proxy_set_header Authorization 'Basic hunter22';`, "proxy_set_header"},
		{`proxy_set_header X-Api-Key hunter22;`, "proxy_set_header"},
		{`{"passwords":["hunter22","hunter23"],"port":80}`, `"port":80`},
		{`{"apiKeys":{"a":"hunter22","b":["hunter23"]},"port":80}`, `"port":80`},
		{`{"log":"{\"password\":\"hunter22\",\"port\":80}","n":1}`, `"n":1`},
		{`{"log":"{\"password\":\"ab\\\"hunter22\",\"port\":80}","n":1}`, `\"port\":80`},
		{`{"a":"{\"b\":\"{\\\"token\\\":\\\"hunter22\\\"}\"}","n":1}`, `"n":1`},
		{`{"msg":"login password=ab\"hunter22 done","n":1}`, `"n":1`},
		{esc + "[33mpassword" + esc + "[0m=" + esc + "[1;31mhunter22" + esc + "[0m port=80", "port=80"},
		{`\u001b[33mpassword\u001b[0m=\u001b[31mhunter22\u001b[0m port=80`, "port=80"},
		{"password=ab&hunter22 port=80", "port=80"},
		{"password=ab,hunter22 port=80", "port=80"},
		{"password=ab;hunter22 port=80", "port=80"},
		{"password=ab'hunter22 port=80", "port=80"},
		{"password=ab)hunter22 port=80", "port=80"},
		{`password="ab"hunter22 port=80`, "port=80"},
		{"--password ab&hunter22 --port 80", "--port 80"},
		{"wlan0: psk=hunter22 port=80", "port=80"},
		{"GET /ics?key=hunter22 HTTP/1.1", "HTTP/1.1"},
		{"GET /ics?a=1&sig=hunter22 HTTP/1.1", "a=1"},
		{"POST https://api.telegram.org/bot123456789:hunter22/sendMessage: 401", "/sendMessage: 401"},
		{"https://hooks.slack.com/services/T0/B0/hunter22 404", "404"},
	} {
		got := Text(c.in)
		leaks(t, c.in, got)
		if !strings.Contains(got, c.keep) {
			t.Errorf("Text(%q) lost %q: %q", c.in, c.keep, got)
		}
	}
}

func TestTextKeepsAnOrdinaryLog(t *testing.T) {
	for _, s := range []string{
		`{"level":"error","msg":"token expired, retrying","tokens":120,"user":"sam"}`,
		"password: incorrect, try again",
		"sudo: sam : TTY=pts/0 ; PWD=/home/sam ; USER=root ; COMMAND=/usr/bin/ls",
		"mkdir -p /srv/app && docker run -p 8080:80 nginx",
		"mysqld: ready for connections. port: 3306",
		"GET /api/items?page=2&limit=50 200",
		"it can't open password database: permission denied"[:20],
		"redis-cli ping",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
	if got := Text(esc + "[31merror" + esc + "[0m: disk full"); got != "error: disk full" {
		t.Errorf("colours: %q", got)
	}
}

func TestCommandFindsTheClientAnywhere(t *testing.T) {
	for _, argv := range [][]string{
		{"CMD", "redis-cli", "-a", "hunter22", "ping"},
		{"CMD", "mysqladmin", "-phunter22 hunter23", "ping"},
		{"CMD-SHELL", "mysqladmin ping -uroot -phunter22"},
		{"/bin/sh", "-c", "exec /usr/bin/redis-cli -a hunter22 ping"},
		{"/sbin/tini", "--", "/usr/bin/redis-cli", "-a", "hunter22 hunter23", "ping"},
		{"mongosh", "-u", "root", "-p", "hunter22", "--eval", "ping"},
	} {
		got := Command(argv)
		leaks(t, strings.Join(argv, " "), got)
		if !strings.Contains(got, "ping") {
			t.Errorf("%q", got)
		}
	}
	if got := Command([]string{"docker-proxy", "-p", "80"}); got != "docker-proxy -p 80" {
		t.Errorf("%q", got)
	}
}

func TestConfigHidesWhatReviewsFound(t *testing.T) {
	for name, s := range map[string]string{
		"yaml map":            "a: 1\ndb_auth:\n  user: hunter22\n  other:\n    x: hunter23\nport: 80\n",
		"yaml list":           "api_keys:\n- hunter22\n- id: hunter23\n  v: hunter24\nport: 80\n",
		"yaml next line":      "password:\n  hunter22: hunter23\nport: 80\n",
		"yaml plain lines":    "password: ab\n  hunter22 hunter23\n\n  hunter24\nport: 80\n",
		"yaml quoted lines":   "password: \"ab\n  hunter22\"\nport: 80\n",
		"yaml in a list":      "users:\n  - password:\n      hunter22 hunter23\n    port: 80\n",
		"yaml secrets map":    "secrets:\n  a: hunter22\nport: 80\n",
		"yaml commented":      "# api_keys:\n#   - x: hunter22\nport: 80\n",
		"yaml block with key": "certificate_key: |-\n  a: hunter22\nport: 80\n",
		"yaml test":           "test:\n  - CMD\n  - redis-cli\n  - -a\n  - hunter22\nport: 80\n",
		"yaml test attached":  "test:\n  - CMD\n  - mysqladmin\n  - \"-phunter22\"\nport: 80\n",
		"yaml flow lines":     "test: [\n  \"CMD\",\n  \"redis-cli\",\n  \"-a\",\n  \"hunter22\"\n]\nport: 80\n",
		"yaml command":        "command: sh -c \"JWT_AUTH=hunter22 redis-cli -a hunter23\"\nport: 80\n",
		"json one line":       `{"port":80,"passwords":["hunter22"],"apiKeys":{"a":"hunter23"},"session":["hunter24"]}`,
		"json lines":          "{\n\"tokens\": [\n\"hunter22\",\n{\"a\":\"hunter23\"}\n],\n\"port\": 80\n}",
		"env by name":         "env:\n  - name: DB_PASSWORD\n    value: hunter22\n  - name: PORT\n    value: 80\n",
		"env by name json":    `{"env":[{"name":"DB_PASSWORD","value":"hunter22"},{"name":"PORT","value":"80"}]}`,
		"env by name lines":   "[\n {\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"hunter22\"\n },\n {\"port\": 80}\n]",
		"xml add":             `<c><add key="DbPassword" value="hunter22"/><add key="Port" value="80"/></c>`,
		"xml add reversed":    `<c><add value="a>hunter22" key="DbPassword"/><add key="Port" value="80"/></c>`,
		"xml property":        `<c><property name="password">hunter22</property><Port>80</Port></c>`,
		"xml cdata":           `<c><Password><![CDATA[hunter22]]></Password><Port>80</Port></c>`,
		"xml lines":           "<c>\n<Password>\nhunter22\n</Password>\n<Port>80</Port>\n</c>",
		"toml lines":          "secret = \"\"\"hunter22\nhunter23\"\"\"\nport = 80\n",
		"properties":          "password=ab\\\nhunter22\nport=80\n",
		"wpa":                 "network={\n  psk=hunter22\n  port=80\n}\n",
		"nginx":               "server {\n  proxy_set_header Authorization \"Basic hunter22\";\n  listen 80;\n}\n",
	} {
		got := Config(s)
		leaks(t, name, got)
		if !strings.Contains(got, "80") {
			t.Errorf("%s lost the port: %s", name, got)
		}
		if strings.Count(got, "\n") != strings.Count(s, "\n") {
			t.Errorf("%s: lines were added or lost: %q", name, got)
		}
	}
}

func TestEnvComments(t *testing.T) {
	got := Env("# see postgres://u:hunter22@db/app\n# the token: hunter23\n# plain words\n")
	leaks(t, "env comment", got)
	if !strings.Contains(got, "@db/app") || !strings.Contains(got, "# plain words") {
		t.Errorf("%q", got)
	}
}

func TestUnitEscapesAndContinuations(t *testing.T) {
	got := Unit(`[Service]
Environment="PASSWORD=ab\"hunter22" "PORT=80"
Environment="A_TOKEN=ab \
  hunter23 hunter24" \
  "COLOR=red"
Environment=SECRET_A=a\ hunter25 'TOKEN_B=hunter26 hunter27' TZ=UTC
ExecStart=/usr/bin/docker run -e JWT_AUTH=hunter28 -p 81:81 redis redis-cli -a hunter29
`)
	leaks(t, "unit", got)
	for _, keep := range []string{"PORT=80", "TZ=UTC", "-p 81:81"} {
		if !strings.Contains(got, keep) {
			t.Errorf("unit lost %q:\n%s", keep, got)
		}
	}
}

func TestKeyLines(t *testing.T) {
	body := strings.Repeat("Ab1+", 16)
	lines := []string{"starting", "app | -----BEGIN RSA PRIVATE KEY-----", "app | Proc-Type: 4,ENCRYPTED", "", "app | " + body, "app | " + body, "app | hunter22==",
		"app | -----END RSA PRIVATE KEY-----", "listening on :80"}
	for _, back := range []bool{false, true} {
		k := KeyLines{Backwards: back}
		var got []string
		for i := range lines {
			if back {
				i = len(lines) - 1 - i
			}
			got = append(got, k.Line(lines[i]))
		}
		all := strings.Join(got, "\n")
		leaks(t, "key", all)
		if strings.Contains(all, body) || !strings.Contains(all, "starting") || !strings.Contains(all, "listening on :80") {
			t.Errorf("backwards %v: %s", back, all)
		}
	}
	// The log starts in the middle of the key, or never ends it.
	var k KeyLines
	if got := k.Line(body); got != Masked {
		t.Errorf("a loose line of a key: %q", got)
	}
	if hex := strings.Repeat("ab12", 16); k.Line(hex) != hex {
		t.Error("a digest was hidden")
	}
	k.Line("-----BEGIN PRIVATE KEY-----")
	if got := k.Line("error: connection refused (111)"); !strings.Contains(got, "refused") || k.Line("done") != "done" {
		t.Errorf("a key cut short hides the log: %q", got)
	}
}

func TestConfigKeepsWhatIsNoSecret(t *testing.T) {
	compose := `services:
  authelia:
    image: ghcr.io/authelia/authelia:4.39
    environment:
      TZ: Etc/UTC
      AUTHELIA_JWT_SECRET: hunter22
    depends_on:
      - redis
  # the database
  keydb:
    image: eqalpha/keydb:6
    command: ["keydb-server", "--requirepass", "hunter23"]
    healthcheck:
      test: ["CMD-SHELL", "mysqladmin ping -h 127.0.0.1 -phunter24 || exit 1"]
    ports:
      - "6379:6379"
`
	got := Config(compose)
	leaks(t, "compose", got)
	for _, keep := range []string{"ghcr.io/authelia/authelia:4.39", "TZ: Etc/UTC", "- redis", "eqalpha/keydb:6", "127.0.0.1", "|| exit 1", "6379:6379"} {
		if !strings.Contains(got, keep) {
			t.Errorf("lost %q:\n%s", keep, got)
		}
	}
	nginx := "server {\n  listen 80;\n  location / {\n    proxy_pass http://app:3000;\n    proxy_set_header Host $host;\n  }\n}\n"
	if got := Config(nginx); got != nginx {
		t.Errorf("nginx: %s", got)
	}
}

// A line of a megabyte must not take more than its length. This takes 0.1 s;
// the limit leaves room for -race on a busy machine.
func TestMaskingIsLinear(t *testing.T) {
	for _, piece := range []string{`password=`, `password="`, `"token":[`, `{`, `\"`, `"'`, `authorization `, `authorization: a `, `mysql -p`, `--token -`, `<Password>`,
		`name: SECRET value `, `value: x name: a `, `redis-cli -a ok `, `password: ok `, `?key=`, `Environment="`, `a=b `, "- -a\n", `cookie: "a`, `<![CDATA[`, `<a><![CDATA[`, `key,-p`, `PWD=/`, `?key=a&key=`, `identified by `, `--user a`, `-u 1:1 `, `docker run -u 1:1 `, `curl -u 1:1 `, `password="a"b`,
		`echo `, `echo a | sudo `, `echo "$A" | sudo -S x `, "A=b; echo $A | sudo -S x\n", `sudo -S a<<<`, `htpasswd -b `, `htpasswd -b a b $A `, `openssl passwd -6 "$(`, `(echo a; `, `usermod -p "`} {
		took := func(size int) time.Duration {
			s := strings.Repeat(piece, size/len(piece))
			start := time.Now()
			Text(s)
			Config(s)
			Unit("[Service]\nEnvironment=" + s)
			Command(strings.Fields(s))
			return time.Since(start)
		}
		// Eight times the text takes eight times as long, or 64 if every piece
		// looks at all the rest.
		small, large := took(16_000), took(128_000)
		if large > 300*time.Millisecond && large > 24*small {
			t.Errorf("%q: 16 KB took %s and 128 KB %s", piece, small, large)
		}
	}
}

// An end that never comes is looked for once.
func TestOpenCDATAIsLinear(t *testing.T) {
	start := time.Now()
	xmlValues(strings.Repeat("<![CDATA[", 150_000))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
}

func FuzzMasking(f *testing.F) {
	for _, s := range []string{`{"a":"{\"token\":\"x\"}"}`, "a:\n  - password: |\n    x\n", `<add key="a" value='b'/>`, "sshpass -p 'x", `Environment="A=b\" c" \` + "\n", "-----BEGIN PRIVATE KEY-----",
		`A='b'; (echo "$A" 2>&1; { echo c; }) | sudo -S x <<< "$(echo d)"`, "htpasswd -nb a `b` \\\n $(c \"d\")", "usermod -p"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		Text(s)
		FeedsPassword(s)
		Unit(s)
		Env(s)
		if got := Config(s); strings.Count(got, "\n") != strings.Count(s, "\n") {
			t.Errorf("%q changed its lines: %q", s, got)
		}
		Command(strings.Split(s, " "))
	})
}

func BenchmarkText(b *testing.B) {
	lines := []string{
		`2026-01-02T03:04:05Z INFO  http request method=GET path=/api/items?page=2 status=200 duration=12ms remote=192.0.2.7`,
		`{"level":"warn","ts":1700000000,"msg":"slow query","table":"items","ms":812,"key":"items:42"}`,
		`[db] checkpoint complete: wrote 120 buffers (0.7%); 0 WAL file(s) added; write=12.1 s, sync=0.1 s`,
	}
	n := 0
	for i := 0; b.Loop(); i++ {
		n += len(Text(lines[i%3]))
	}
	b.SetBytes(int64(n / b.N))
}
