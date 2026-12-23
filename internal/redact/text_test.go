package redact

import (
	"strings"
	"testing"
)

// The secret of every case is «hunter» plus digits, so a leak is easy to see.
func leaks(t *testing.T, name, got string) {
	t.Helper()
	if strings.Contains(got, "hunter") {
		t.Errorf("%s leaks: %s", name, got)
	}
}

func TestTextHidesSecrets(t *testing.T) {
	for _, s := range []string{
		"connecting to postgres://app:hunter22@db:5432/app",
		`login failed password=hunter22 user=app`,
		`{"level":"info","apiKey":"hunter22 with spaces","n":1}`,
		"Authorization: Basic hunter22hunter22",
		"authorization: Bearer hunter22.hunter22",
		"using bearer hunter22hunter22",
		"--db-pass hunter22 --verbose",
		"curl -u admin:hunter22 http://x",
		"Environment=DB_PASSWORD=hunter22 TZ=UTC",
		`Environment="SMTP_PASSWORD=hunter22"`,
		"token: ghp_hunter22hunter22hunter22",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nhunter22\n-----END OPENSSH PRIVATE KEY-----",
		"Set-Cookie: sid=hunter22; Path=/",
	} {
		leaks(t, s, Text(s))
	}
}

func TestTextKeepsTheDiagnosis(t *testing.T) {
	for _, s := range []string{
		"token: expired",
		"pam_unix(sshd:session): session opened for user root",
		"authentication failure; rhost=192.0.2.4",
		"max_tokens=4096 prompt tokens: 120",
		"dial tcp 192.0.2.10:5432: connect: connection refused",
		"ExecStart=/usr/bin/restic backup /srv",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}

func TestCommandHidesSecrets(t *testing.T) {
	for _, argv := range [][]string{
		{"/usr/bin/mysqldump", "-u", "root", "-phunter22", "app"},
		{"sshpass", "-p", "hunter22", "ssh", "host"},
		{"redis-cli", "-a", "hunter22", "ping"},
		{"app", "--password", "hunter22 with spaces"},
		{"app", "--password=hunter22 with hunter22"},
		{"env", "SECRET_KEY=hunter22 hunter22", "app"},
		{"sh", "-c", "curl -u a:hunter22 http://x; DB_PASSWORD=hunter22 run"},
		{"app", "--quiet-auth", "--token", "hunter22"},
		{"postgres: app hunter password=hunter22"[:13], "redis://:hunter22@cache"},
	} {
		leaks(t, strings.Join(argv, " "), Command(argv))
	}
	if got := Command([]string{"/usr/sbin/nginx", "-g", "daemon off;"}); got != "/usr/sbin/nginx -g daemon off;" {
		t.Errorf("nginx = %q", got)
	}
}

func TestEnvHidesEverything(t *testing.T) {
	got := Env("# a comment\nTZ=UTC\nexport KEY=\"hunter22\nhunter23\"\n#OLD=hunter22\nhunter24\nEMPTY=\n")
	leaks(t, "env", got)
	for _, keep := range []string{"# a comment", "TZ=", "KEY=", "OLD=", "EMPTY="} {
		if !strings.Contains(got, keep) {
			t.Errorf("env lost %q: %s", keep, got)
		}
	}
}

func TestConfigHidesSecretsInEveryFormat(t *testing.T) {
	for name, s := range map[string]string{
		"yaml":       "auth:\n  password: hunter22\n  api_keys:\n    - hunter22\n    - \"hunter23\"\nport: 80\n",
		"yaml block": "private_key: |\n  hunter22\n  hunter23\nport: 80\n",
		"json":       "{\"a\":1,\"db\":{\"password\":\"hunter22\",\"port\": 80}}",
		"json list":  "{\n  \"tokens\": [\n    \"hunter22\",\n    \"hunter23\"\n  ],\n  \"port\": 80\n}",
		"ini":        "[db]\npassword = hunter22\n; password = hunter23\nport = 80\n",
		"toml":       "secret = \"\"\"\nhunter22\nhunter23\"\"\"\nport = 80\n",
		"xml":        "<Config><ApiKey>hunter22</ApiKey><Port>80</Port></Config>",
		"redis":      "port 80\nrequirepass hunter22\nmasterauth hunter23\n",
		"commented":  "# password: hunter22\nport: 80\n",
		"pem":        "port: 80\n-----BEGIN RSA PRIVATE KEY-----\nhunter22\n-----END RSA PRIVATE KEY-----\n",
		"compose":    "services:\n  db:\n    environment:\n      - POSTGRES_PASSWORD=hunter22\n    command: [\"--requirepass\", \"hunter23\"]\n    ports: [\"80:80\"]\n",
	} {
		got := Config(s)
		leaks(t, name, got)
		if !strings.Contains(got, "80") {
			t.Errorf("%s lost the port: %s", name, got)
		}
	}
}

func TestUnitHidesSecrets(t *testing.T) {
	got := Unit(`[Service]
PrivateTmp=yes
Environment=TZ=UTC JWT_AUTH=hunter22 PORT=8080
Environment="SMTP_PASSWORD=hunter22 with hunter23" "COLOR=red"
Environment=A=1 \
  "SESSION_KEY=hunter22" \
  COOKIE=hunter22
SetCredential=db:hunter22
ExecStart=/usr/bin/app --token hunter22 --port 80
`)
	leaks(t, "unit", got)
	for _, keep := range []string{"PrivateTmp=yes", "TZ=UTC", "PORT=8080", "COLOR=red", "A=1", "--port 80"} {
		if !strings.Contains(got, keep) {
			t.Errorf("unit lost %q:\n%s", keep, got)
		}
	}
}
