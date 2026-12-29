package redact

import (
	"strings"
	"testing"
)

func TestSecretNames(t *testing.T) {
	for _, name := range []string{
		"SMTP_CREDS", "smtpCreds", "CREDS_FILE_CONTENT", "ConnectionStrings__Default", "CONNECTION_STRING", "DBPW", "DB_PW", "PW", "PW_ADMIN",
		"JWT", "APP_JWT", "BEARER", "WALLET_MNEMONIC", "GITHUB_PAT", "PLEX_CLAIM",
	} {
		s := name + ": hunter2"
		for how, mask := range map[string]func(string) string{"Compose": Compose, "Config": Config} {
			if got := mask(s); strings.Contains(got, "hunter2") {
				t.Errorf("%s: %q gave %q", how, s, got)
			}
		}
	}
	for _, name := range []string{
		"PATH", "TZ", "PUID", "HTTP_PATH", "DISPATCH", "COMPAT", "CREDSTORE_DIR", "PATTERN", "CLAIM_ROOMS", "OIDC_GROUPS_CLAIM_NAME", "GROUPS_CLAIM", "UPWARD",
	} {
		if SecretName(name) {
			t.Errorf("%s is no secret", name)
		}
	}
}

// PWD and OLDPWD are hidden in a compose file by their letters, as before, and
// shown in a log, where they are the shell's folder.
func TestShellFolder(t *testing.T) {
	for _, s := range []string{"PWD=/srv/app", "OLDPWD=/srv"} {
		if got := Text(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// A proposed fix is applied by line number to the real file.
func TestConfigKeepsTheLines(t *testing.T) {
	s := "<p name=\"password\" value=\"hunter\n2\"/>\nimage: acme/app:1\n"
	if got := Config(s); strings.Count(got, "\n") != strings.Count(s, "\n") || strings.Contains(got, "hunter") {
		t.Errorf("%q", got)
	}
}
