package redact

import "testing"

func TestTextHidesAPasswordFromTheInput(t *testing.T) {
	for _, s := range []string{
		"echo hunter22 | passwd --stdin sam",
		"echo -n 'hunter|22' | sudo passwd --stdin sam",
		"echo 'sam:hunter22' | chpasswd",
		`echo "sam:hunter22" | sudo chpasswd -c SHA512`,
		`printf 'sam:%s\n' hunter22 | /usr/sbin/chpasswd`,
		`printf 'hunter22\nhunter22\n' | passwd sam`,
		"echo sam:hunter22 | docker exec -i web chpasswd",
		"id sam && echo sam:hunter22|chpasswd && id",
		"chpasswd <<< 'sam:hunter22'",
		"passwd --stdin sam <<<hunter22",
		"chpasswd <<EOF\nsam:hunter22\nlee:hunter23\nEOF",
	} {
		leaks(t, s, Text(s))
	}
}

func TestTextKeepsWhatIsNotAPasswordFromTheInput(t *testing.T) {
	for _, s := range []string{
		`echo "sam:$NEW" | chpasswd`,
		"echo start; cat /root/users | chpasswd",
		"echo done | tee /tmp/out; passwd -S sam",
		"echo sam | grep -f - /etc/passwd",
		"passwd --lock sam",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}
