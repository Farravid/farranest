package redact

import (
	"strings"
	"testing"
)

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
		"cat >> /etc/passwd <<EOF\nsam:x:1001:1001::/home/sam:/bin/sh\nEOF",
		"echo hello | grep chpasswd",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}

func TestFeedsPassword(t *testing.T) {
	pw := "hunter" + "22"
	for _, s := range []string{
		"(echo PW; echo PW) | passwd sam",
		"echo PW | sudo -u root passwd sam",
		`printf "PW\nPW\n" | docker exec -i web passwd sam`,
		"yes PW | passwd sam",
		"passwd --stdin sam <<EOF\nPW\nEOF",
		"cat <<EOF | chpasswd\nsam:PW\nEOF",
		"echo sam:PW |\n chpasswd",
		// Forms nobody listed: what is not known to be safe is refused.
		`NEW=PW; echo "sam:$NEW" | chpasswd`,
		`echo "sam:${NEW:-PW}" | chpasswd`,
		`echo "sam:$(echo PW)" | chpasswd`,
		"echo sam:PW > /tmp/u; chpasswd < /tmp/u",
		"cat /root/users | chpasswd; echo sam:PW | chpasswd",
		"passwd -S sam; echo PW | passwd sam",
		"which chpasswd && echo sam:PW | $(which chpasswd)",
		"sh -c 'id | grep sam'; echo 'sam:PW' | chpasswd; echo 'done'",
		"bash -c \"echo sam:PW | chpasswd\"",
		"bash <<EOF\npasswd sam\nPW\nPW\nEOF",
		"tee /tmp/u <<< sam:PW && /usr/sbin/chpasswd < /tmp/u",
		"echo sam:PW | tee /dev/null |& chpasswd",
		"echo sam:PW | \\\n chpasswd",
	} {
		if s = strings.ReplaceAll(s, "PW", pw); !FeedsPassword(s) {
			t.Errorf("passes: %q", s)
		}
	}
	for _, s := range []string{
		`echo "sam:$NEW" | chpasswd`,
		`printf 'sam:%s\n' "$NEW" | sudo chpasswd`,
		`printf '%s\n%s\n' "$NEW" "$NEW" | docker exec -i web passwd sam`,
		"cat /root/users | chpasswd",
		"cat /root/users | sudo chpasswd 2>&1 && echo ok",
		"chpasswd < /root/users && echo ok",
		`NEW=$(cat /root/new); echo "sam:$NEW" | chpasswd`,
		`read -r NEW < /root/new && passwd --stdin sam <<< "$NEW"`,
		"cat >> /etc/passwd <<EOF\nsam:x:1001:1001::/home/sam:/bin/sh\nEOF",
		"echo hello | grep chpasswd",
		`journalctl -u ssh | grep -E "sudo|passwd"`,
		"echo done | tee /tmp/out; passwd -S sam",
		"echo sam | grep -f - /etc/passwd",
		"passwd --lock sam",
		"passwd sam",
		"systemctl restart web.service | cat",
	} {
		if FeedsPassword(s) {
			t.Errorf("refused: %q", s)
		}
	}
}
