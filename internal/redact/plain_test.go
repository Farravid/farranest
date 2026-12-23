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
