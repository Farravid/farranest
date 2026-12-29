package redact

import (
	"strings"
	"testing"
)

// carriesPassword are commands with the password PW in plain sight, as an
// argument or on its way to the input of the program that takes it.
var carriesPassword = []string{
	"(echo PW; echo PW) | smbpasswd -s -a sam",
	`printf 'PW\nPW\n' | docker exec -i samba smbpasswd -a -s sam`,
	`usermod -p "$(openssl passwd -6 PW)" sam`,
	`usermod -p "$(openssl passwd -6 'PW')" sam`,
	`usermod -p "$(echo PW | openssl passwd -6 -stdin)" sam`,
	"openssl passwd -6 -salt abc PW",
	"useradd -m -p PW sam",
	"sudo useradd -mp PW sam",
	"usermod -p 'PW' sam",
	"usermod -pPW sam",
	"htpasswd -b /etc/nginx/.htpasswd sam PW",
	`htpasswd -b /etc/nginx/.htpasswd sam "PW"`,
	"htpasswd -nbB sam PW",
	"htpasswd -bB -C 10 /etc/nginx/.htpasswd sam PW",
	"docker run --rm httpd htpasswd -nbB sam PW > /tmp/x",
	"sh -c 'htpasswd -b /etc/nginx/.htpasswd sam PW' && echo ok",
	"echo PW | htpasswd -i /etc/nginx/.htpasswd sam",
	"pihole setpassword PW",
	"pihole -a -p PW",
	"docker exec pihole pihole setpassword PW",
	"mysqladmin -u root password PW",
	"mysqladmin -u root -h db.example.com password 'PW'",
	"mariadb-admin -u root password PW",
	"grafana-cli admin reset-admin-password PW",
	"docker exec grafana grafana cli --homepath /usr/share/grafana admin reset-admin-password PW",
	"echo PW | docker login -u sam --password-stdin",
	"echo PW | docker login registry.example.com -u sam --password-stdin && docker pull web",
	"printf %s PW | podman login --username sam --password-stdin registry.example.com",
	"docker login -u sam --password-stdin <<< PW",
	"echo PW | sudo -S systemctl restart web",
	"echo 'PW' | sudo -u root -S id",
	"echo PW | sudo -kS id",
	"id; echo PW | /usr/bin/sudo -S id",
	`sh -c "echo PW | sudo -S id"`,
	"echo PW | tee /dev/null | sudo -S id",
	"{ echo PW; } | sudo -S id",
	"echo PW 2>&1 |\n sudo -S id",
	"echo -n PW | cryptsetup luksOpen /dev/sdb1 data -",
	"echo PW | cryptsetup -q luksFormat /dev/sdb1",
	`NEW=PW; echo "$NEW" | sudo -S id`,
	`NEW='PW'; htpasswd -b /etc/nginx/.htpasswd sam "$NEW"`,
	`echo "$(echo PW)" | sudo -S id`,
}

func TestHidesAPasswordInACommand(t *testing.T) {
	// In single quotes, $ is one more character of the password.
	for _, pw := range []string{"hunter" + "22", "'$hunter" + "22'"} {
		for _, s := range carriesPassword {
			if pw[0] == '\'' {
				if strings.Contains(s, "'") || strings.Contains(s, `"`) || strings.Contains(s, "-pPW") {
					continue
				}
			}
			s = strings.ReplaceAll(s, "PW", pw)
			if !FeedsPassword(s) {
				t.Errorf("passes: %q", s)
			}
			leaks(t, s, Text(s))
		}
	}
	for _, s := range []string{
		"docker login --password-stdin <<EOF\nPW\nEOF",
		"cat <<EOF | sudo -S id\nPW\nEOF",
		"docker login --password-stdin <<'EOF'\n$PW\nEOF",
		"echo 'sam:$PW' | chpasswd",
		"echo '$PW' | passwd --stdin sam",
		`printf 'sam:$PW\n' | chpasswd`,
	} {
		if s = strings.ReplaceAll(s, "PW", "hunter"+"22"); !FeedsPassword(s) {
			t.Errorf("passes: %q", s)
		}
	}
	leaks(t, "echo", Text("echo 'sam:$hunter"+"22' | chpasswd"))
}

// Neither refused as a command nor changed as a text.
func TestKeepsCommandsWithoutAPassword(t *testing.T) {
	for _, s := range []string{
		// The password comes from a file or a variable.
		"openssl passwd -6 -stdin < /root/new",
		"openssl passwd -6 -in /root/new",
		`openssl passwd -6 "$(cat /root/new)"`,
		`usermod -p "$(cat /root/hash)" sam`,
		`usermod -p "$(openssl passwd -6 -stdin < /root/new)" sam`,
		`useradd -m -p "$HASH" sam`,
		`htpasswd -b /etc/nginx/.htpasswd sam "$NEW"`,
		"htpasswd -bB -C 10 /etc/nginx/.htpasswd sam $NEW",
		"htpasswd -i /etc/nginx/.htpasswd sam < /root/new",
		"cat /root/new | htpasswd -i /etc/nginx/.htpasswd sam",
		`pihole setpassword "$(cat /root/new)"`,
		`mysqladmin -u root password "$NEW"`,
		`grafana-cli admin reset-admin-password "$(cat /root/new)"`,
		"grafana-cli --homepath /usr/share/grafana admin reset-admin-password --password-from-stdin < /root/new",
		"cat /root/token | docker login -u sam --password-stdin",
		"docker login -u sam --password-stdin < /root/token",
		`echo "$NEW" | docker login -u sam --password-stdin`,
		`printf '%s\n' "$NEW" | docker login -u sam --password-stdin`,
		`docker login -u sam --password-stdin <<< "$NEW"`,
		"docker login -u sam --password-stdin <<EOF\n$NEW\nEOF",
		"echo start; cat /root/new | sudo -S id",
		"echo start && (id; cat /root/new) | sudo -S id",
		"echo start\ncat /root/new | sudo -S id; echo done",
		`NEW=$(cat /root/new); echo "$NEW" | sudo -S id`,
		"cryptsetup luksOpen /dev/sdb1 data -d /root/key",
		"cat /root/key | cryptsetup luksOpen /dev/sdb1 data -",
		"echo YES | cryptsetup luksFormat /dev/sdb1 -d /root/key",
		`printf '%s\n%s\n' "$NEW" "$NEW" | smbpasswd -s -a sam`,
		`printf 'sam:%s\n' "$NEW" | sudo chpasswd`,

		// Nobody's password.
		"smbpasswd -e sam",
		"useradd -m -s /bin/bash -G docker sam",
		"useradd --system --no-create-home web",
		"usermod -aG docker sam",
		"usermod -L sam",
		"usermod -p '!' sam",
		"htpasswd -D /etc/nginx/.htpasswd sam",
		"htpasswd -c /etc/nginx/.htpasswd sam",
		"cat /etc/nginx/.htpasswd",
		"pihole status",
		"pihole -g",
		"pihole restartdns",
		"docker run -d --name pihole -p 53:53/udp -v data:/etc/pihole pihole/pihole",
		"mysqladmin -u root status",
		"mysqladmin ping -h db",
		"grafana-cli plugins ls",
		"openssl rand -hex 16",
		"openssl x509 -in /etc/ssl/web.crt -noout -dates",
		"cryptsetup status data",
		"echo hello | sudo tee /etc/motd",
		"echo 'vm.swappiness=10' | sudo tee -a /etc/sysctl.conf",
		"echo 3 | sudo tee /proc/sys/vm/drop_caches",
		"echo y | sudo apt install cryptsetup",
		"echo '{}' | sudo curl -sS -d @- http://192.0.2.10/api",
		"yes | sudo apt-get upgrade",
		"echo dm_crypt | sudo tee -a /etc/modules",
		"echo sam | grep -c cryptsetup",
		"sudo -n systemctl restart nginx",
		"sudo -S systemctl restart nginx",
		"systemctl restart web.service && systemctl status web.service --no-pager",
		"journalctl -u ssh --since '1 hour ago' | grep -i failed | tail -n 50",
		"docker compose -f /opt/web/compose.yaml pull && docker compose -f /opt/web/compose.yaml up -d",
		"docker system prune -af",
		"docker logs --tail 100 web 2>&1 | grep -i error",
		"docker exec -i db pg_dumpall -U postgres > /backup/db.sql",
		"apt-get update && apt-get -y upgrade",
		"df -h; free -m; uptime",
		"du -xsh /var/* 2>/dev/null | sort -h | tail",
		"find /var/log -name '*.gz' -mtime +30 -delete",
		"chown -R 1000:1000 /srv/data",
		"rsync -a --delete /srv/data/ /mnt/backup/data/",
		"tar -czf /backup/etc.tgz /etc",
		"zfs list -t snapshot | wc -l",
		"for c in $(docker ps -q); do docker inspect $c --format '{{.Name}}'; done",
		"cat > /etc/cron.d/x <<EOF\n0 3 * * * root /usr/local/bin/backup\nEOF",
		"sed -i 's/^Port .*/Port 2222/' /etc/ssh/sshd_config && systemctl reload ssh",
		`printf '%s\n' "it's done" | wall`,
		"passwd -l sam",
		"getent passwd sam",
	} {
		if FeedsPassword(s) {
			t.Errorf("refused: %q", s)
		}
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}

func TestTextHidesAnArgumentInALog(t *testing.T) {
	const sudo = "Mar  3 10:00:01 nas sudo:      sam : TTY=pts/0 ; PWD=/home/sam ; USER=root ; COMMAND=/usr/bin/"
	pw := "hunter" + "22"
	for s, want := range map[string]string{
		sudo + "htpasswd -b /etc/nginx/.htpasswd sam hunter22\nnext line": sudo + "htpasswd -b /etc/nginx/.htpasswd sam ‹hidden›\nnext line",
		sudo + "mysqladmin -u root password hunter22":                     sudo + "mysqladmin -u root password ‹hidden›",
		`{"cmd":"htpasswd -b /data/users sam hunter22","exit":0}`:         `{"cmd":"htpasswd -b /data/users sam ‹hidden›","exit":0}`,
		"nas CRON[812]: (root) CMD (echo hunter22 | sudo -S reboot)":      "nas CRON[812]: (root) CMD (echo ‹hidden› | sudo -S reboot)",
	} {
		if got := Text(s); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
	if got := Command([]string{"/usr/bin/htpasswd", "-b", "/data/users", "sam", pw}); strings.Contains(got, pw) {
		t.Errorf("Command: %q", got)
	}
	for _, s := range []string{
		"openssl passwd failed: can't open the file",
		"run pihole setpassword to change it",
		"useradd -p is not safe",
		"usermod: user sam doesn't exist; echo yes said the operator, and sudo -S is off",
		"new user: name=sam, UID=1001, GID=1001, home=/home/sam, shell=/bin/sh, from=useradd ",
		"see htpasswd -b in the manual",
		"mysqladmin password change required",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}
