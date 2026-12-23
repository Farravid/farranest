package redact

import (
	"strings"
	"testing"
)

func TestHeadersInsideAFile(t *testing.T) {
	for name, s := range map[string]string{
		"healthcheck list": "services:\n  a:\n    healthcheck:\n      test: [\"CMD\", \"curl\", \"-H\", \"Authorization: Bearer H\", \"http://a\"]\n",
		"command":          "command: curl -H \"Authorization: Bearer H\" http://a\n",
		"wget":             "command: wget --header='Authorization: Bearer H' http://a\n",
		"flow map":         "headers: {Authorization: Bearer H}\n",
		"yaml map":         "headers:\n  Authorization: Token H\n",
		"json list":        `{"headers": ["Authorization: Bearer H", "Accept: a"]}`,
		"json pairs":       `{"headers": [{"name": "Authorization", "value": "Bearer H"}]}`,
		"nginx more":       "more_set_input_headers \"Authorization: Bearer H\";\n",
		"nginx proxy":      "proxy_set_header Authorization \"Bearer H\";\n",
		"proxy auth":       "header: Proxy-Authorization: Basic H\n",
		"otel":             "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Basic H\n",
		"otel yaml":        "environment:\n  - OTEL_EXPORTER_OTLP_HEADERS=Authorization=Basic H\n",
		"second cookie":    "header: \"Cookie: a=H; b=H\"\n",
	} {
		s = strings.ReplaceAll(s, "H", "hunter22")
		s = strings.NewReplacer("Ohunter22EADERS", "OHEADERS", "-hunter22 ", "-H ", "\"-hunter22\"", "\"-H\"", "_hunter22EADERS", "_HEADERS").Replace(s)
		leaks(t, name, Config(s))
		leaks(t, name+" as text", Text(s))
	}
}

func TestSecretsWithNoNameNextToThem(t *testing.T) {
	for _, s := range []string{
		"A temporary password is provided for this session: hunter22",
		"[Note] A temporary password is generated for root@localhost: hunter22,x",
		"curl --user a:hunter22 http://a",
		"curl --user=a:hunter22 http://a",
		"curl --proxy-user a:hunter22 http://a",
		"docker exec web curl -u 1000:hunter22 http://a",
		"dsn app:hunter22@tcp(db:3306)/app",
		"dsn app:hunter22@unix(/run/mysqld.sock)/app",
		"CREATE USER 'a'@'%' IDENTIFIED BY 'hunter22';",
		"CREATE USER a IDENTIFIED WITH caching_sha2_password BY 'hunter 22';",
		"ALTER USER a WITH PASSWORD 'hunter22';",
		"tk_" + strings.Repeat("hunter22", 4),
		"sk_live_" + strings.Repeat("hunter22", 3),
		"rk_test_" + strings.Repeat("hunter22", 3),
		"AIza" + strings.Repeat("hunter2", 5),
		"npm_" + strings.Repeat("hunter22", 5),
		"hvs." + strings.Repeat("hunter22", 3),
		"login of a pass=hunter22 failed",
		"GET /a?apikey=hunter22&page=2",
	} {
		leaks(t, s, Text(s))
		leaks(t, s, Config("a: "+s+"\n"))
	}
	leaks(t, "argv", Command([]string{"curl", "--user", "a:hunter22", "http://a"}))
	for _, s := range []string{
		"tls {\n\tdns cloudflare hunter22\n}", "{\n\tacme_dns cloudflare hunter22\n}", "# dns cloudflare hunter22",
		"secrets:\n  db:\n    file: ./a\n  token: hunter22\nport: 80",
		"services:\n  a:\n    image: a\nsecrets:\n  db: hunter22\n",
		"services:\n  a:\n    secrets:\n      - db\n    environment:\n      DB_PASSWORD: hunter22\n",
		"services:\n  a:\n    image: a\nsecrets:\n  db:\n    content: hunter22\n",
		"session_secret_timeout: hunter22", "DB_PASSWORD_FILE: hunter22",
	} {
		leaks(t, s, Config(s))
	}
}

func TestTextKeepsWhatLooksLikeASecret(t *testing.T) {
	for _, s := range []string{
		"docker run -u 1000:1000 --name a img",
		"docker run --user 1000:1000 img",
		"systemctl --user status a.service: failed",
		"cannot fetch token: 401 Unauthorized",
		"cannot fetch token: connection refused by 192.0.2.7",
		`Unexpected token: "}" at line 3`,
		`Unexpected token: "<" in JSON`,
		"pass=30 fail=1",
		"pass: 30, skip: 2, fail: 1",
		"compass: heading north",
		"mongo -p 27017 --host db",
		"DB_PASSWORD_FILE=/run/secrets/db",
		"max_tokens=4096",
	} {
		if got := Text(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
	if got := Text("GET /a?apikey=hunter22&page=2 500"); !strings.HasSuffix(got, "&page=2 500") {
		t.Errorf("the rest of the query is gone: %q", got)
	}
	argv := []string{"docker", "run", "-u", "1000:1000", "img"}
	if got := Command(argv); got != strings.Join(argv, " ") {
		t.Errorf("argv became %q", got)
	}
}

func TestConfigKeepsWhatLooksLikeASecret(t *testing.T) {
	for _, s := range []string{
		"services:\n  a:\n    secrets:\n      - db\n      - source: key\n        target: /run/key\n        mode: 0400\n    ports:\n      - 80:80\nsecrets:\n  db:\n    file: ./secrets/db.txt\n  key:\n    external: true\n",
		"DISABLE_AUTH: true\n", "      DISABLE_AUTH: \"true\"\n", "DISABLE_AUTH=true\n",
		"DB_PASSWORD_FILE: /run/secrets/db\n", "      - DB_PASSWORD_FILE=/run/secrets/db\n",
		"max_tokens: 4096\n", "session_timeout: 30m\n", "auth_session_timeout = 3600\n",
		"proxy_set_header Authorization $http_authorization;\n",
		"tls {\n\tdns cloudflare {env.CF_API_TOKEN}\n}\n", "acme_dns cloudflare {$CF_API_TOKEN}\n", "dns cloudflare {\n",
		"command: docker run -u 1000:1000 img\n",
	} {
		if got := Config(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// The AI edits what Compose leaves, so it goes on hiding all it hid.
func TestComposeForEditingStaysStrict(t *testing.T) {
	if got := Compose("DISABLE_AUTH: true"); strings.Contains(got, "true") {
		t.Error(got)
	}
}

// What the exceptions must not let through: each looks for the whole name and
// the whole value.
func TestExceptionsAreAnchored(t *testing.T) {
	const pin = "482913"
	hides := func(how, s, got string) {
		t.Helper()
		if strings.Contains(got, pin) || strings.Contains(got, "hunter") || strings.Contains(got, "#22") {
			t.Errorf("%s, %q gave %q", how, s, got)
		}
	}
	for _, name := range []string{
		"ADMIN_TOKEN", "admin_token", "adminToken", "ADMIN_TOKENS", "domain-token", "max_token", "gemini_tokens", "INPUT_TOKEN",
		"session_secret", "timeout_token", "token_lifetime", "cookie_max_age", "session_timeout", "max_password_tokens", "session_timeout_key", "mysession_timeout_password", "token_port", "password_length", "DB_PASSWORD_LIMIT",
		"intercomPassword", "standbyPassword", "derbyPassword", "telecomPassword", "comPass", "compassKey", "compass_password", "bypassToken", "passenger_password", "passive_token",
		"DB_PASSWORD_FILE", "PASSWORD_FILENAME",
	} {
		for _, v := range []string{pin, "hunter22"} {
			for _, f := range []string{"N: V", "N=V", "  - N=V", "N: \"V\"", `{"N": "V"}`, `{"N": V}`, "<N>V</N>", "<add key=\"N\" value=\"V\"/>", "- name: N\n  value: V", "N = V  ; a"} {
				s := strings.NewReplacer("N", name, "V", v).Replace(f)
				hides("config", s, Config(s))
			}
			s := name + "=" + v
			hides("unit", s, Unit("[Service]\nEnvironment="+s+"\nEnvironment=\""+s+"\"\n"))
			hides("command", s, Command([]string{"a", s, "--" + s}))
		}
	}
	for _, s := range []string{
		"intercomPassword: 482913", "standbyPassword=hunter22", "comPass: 482913", "compass=482913", "my_compass: 482913",
		"curl -d 'username=admin&password=hunter#22' http://a",
		"curl -d 'username=admin&password=a&hunter22' http://a",
		"curl -d 'username=admin&password=a&hunter=22' http://a",
		"GET /a?password=a&hunter22", "GET /a?api_tokens=482913&b=1", "GET /a?password=a#22&b=1",
		"login user=a pass=482913 failed=3", "pass=482913 fail=3", "pass=482913\nfail=1",
		"token: 482913 Unauthorized", "API_TOKEN: 482913 Not Found", "cannot validate token: 482913",
		"cannot fetch token: 482913", "cannot fetch token: hunter22 Unauthorized", "Unexpected token: hunter22", `Unexpected token: "482913"`, "token: }hunter22",
		"docker run img tool -u 1000:482913",
		"docker run img; smbclient -u 1000:482913", "tool -u 1000:482913",
		"redis-cli -a 482913", "mongo -p 482913",
		"proxy_set_header X-Token $hunter22;", "proxy_set_header X-Token \"$http_a hunter22\";",
	} {
		hides("text", s, Text(s))
		hides("config", s, Config("a: "+s))
		hides("command", s, Command(strings.Fields(s)))
	}
	for _, s := range []string{
		"docker exec web curl -u 1000:48291 a", "docker run img tool -u 1000:48291", "docker run --rm img -u 1000:48291",
		"docker run --rm img smbclient -u 1000:48291", "sshpass -p 27017 ssh a", "redis-cli -a 27017",
	} {
		for how, got := range map[string]string{"text": Text(s), "config": Config("command: " + s), "command": Command(strings.Fields(s))} {
			if strings.Contains(got, "48291") || strings.Contains(got, "27017") {
				t.Errorf("%s, %q gave %q", how, s, got)
			}
		}
	}
	// The error is only shown when fetching a token is what failed.
	if got := Text("server token: 401 Unauthorized"); !strings.Contains(got, "token: "+Masked) {
		t.Errorf("shown: %q", got)
	}
}

func TestSecretsOfAComposeFile(t *testing.T) {
	const head = "services:\n  a:\n    image: a\n"
	for name, s := range map[string]string{
		"comment":            head + "secrets:\n  # db: hunter22\n  # hunter22\n  db:\n    external: true\n",
		"service comment":    head + "    secrets:\n      # - hunter22\n      - db\nsecrets:\n  db:\n    file: ./a\n",
		"undeclared item":    head + "    secrets:\n      - hunter22\n",
		"undeclared source":  head + "    secrets:\n      - source: hunter22\n",
		"not a compose list": "a:\n  secrets:\n    - db\n    - hunter22\nsecrets:\n  db:\n    file: ./a\n",
		"not a compose name": "services:\n  - a\nsecrets:\n  name: hunter22\n",
		"name below":         "services:\n  a:\n    b: 1\nsecrets:\n  db:\n    name: hunter22\n",
		"environment":        "services:\n  a:\n    b: 1\nsecrets:\n  db:\n    environment: hunter22\n",
		"block":              head + "secrets:\n  db: |\n    hunter22:\n    external: true\n  b:\n    file: ./a\n",
		"block below":        head + "secrets:\n  db:\n    content: |\n      hunter22:\n",
		"below a name":       head + "secrets:\n  db:\n    hunter22:\n",
		"path in a block":    head + "secrets:\n  db:\n    content: |\n      file: /hunter22\n",
		"file without name":  "secrets:\n  file: /hunter22\n",
		"top item":           head + "secrets:\n  - hunter22\n",
	} {
		leaks(t, name, Config(s))
	}
	// Without «services:» it is another kind of file.
	if got := Config("secrets:\n  db:\n    file: /a/b\n"); strings.Contains(got, "/a/b") {
		t.Errorf("shown in a file that is no compose: %q", got)
	}
}

func TestPlainInUnitsAndCommands(t *testing.T) {
	s := "[Service]\nEnvironment=DISABLE_AUTH=true \"DB_PASSWORD_FILE=/run/secrets/db\" LLM_MAX_TOKENS=4096\n"
	if got := Unit(s); got != s {
		t.Errorf("unit: %q", got)
	}
	argv := []string{"a", "DISABLE_AUTH=true", "--session_timeout=30m", "--max-tokens=4096"}
	if got := Command(argv); got != strings.Join(argv, " ") {
		t.Errorf("command: %q", got)
	}
}
