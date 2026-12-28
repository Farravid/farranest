# What the bench mounts: the programs in /opt/farranest, and the folders of the
# two sockets.
set -eu
# A cgroup with processes of its own can't limit those below it, and the
# homelab's containers have memory limits.
cd /sys/fs/cgroup
mkdir -p house
for p in $(cat cgroup.procs); do echo "$p" >house/cgroup.procs 2>/dev/null || :; done
sed 's/^/+/; s/ / +/g' cgroup.controllers >cgroup.subtree_control
cd /
podman system service --time 0 unix:///run/podman/podman.sock &
while [ ! -S /run/podman/podman.sock ]; do sleep 0.1; done
# The hub runs outside, as another user, and refuses an agent that is root.
chmod 666 /run/podman/podman.sock
while [ ! -S /run/farranest/agent.sock ]; do sleep 0.1; done
chmod 666 /run/farranest/agent.sock

# The agent, which is not root, asks systemd to run an approved command.
mkdir -p /run/dbus
dbus-daemon --config-file=/etc/bus.conf --fork
/opt/farranest/systemd &

# The agent reads an invented machine: the load, the memory and the sensors of
# the one the bench runs on say nothing about the homelab.
fake=/run/machine
mkdir -p $fake
cat >$fake/meminfo <<END
MemTotal:        8069340 kB
MemFree:         3411208 kB
MemAvailable:    5530112 kB
SwapTotal:             0 kB
SwapFree:              0 kB
END
echo "0.18 0.22 0.20 1/312 4711" >$fake/loadavg
i=0
tick() {
  i=$((i + 5))
  echo "cpu  $((i * 14)) 0 $((i * 8)) $((i * 378)) 0 0 0 0 0 0" >$fake/stat
  echo "$((777600 + i)).00 0.00" >$fake/uptime
}
tick
while sleep 5; do tick; done &
cpus=
n=0
c=0
while [ $n -lt 4 ] && [ $c -lt 1024 ]; do
  if taskset -c $c true 2>/dev/null; then
    cpus=$cpus,$c
    n=$((n + 1))
  fi
  c=$((c + 1))
done
export fake cpus="${cpus#,}"
exec unshare -m sh -euc '
  for f in meminfo loadavg stat uptime; do mount --bind $fake/$f /proc/$f; done
  for d in hwmon drm dmi; do [ ! -d /sys/class/$d ] || mount -t tmpfs tmpfs /sys/class/$d; done
  if [ -d /sys/class/dmi ]; then mkdir /sys/class/dmi/id; echo 3 >/sys/class/dmi/id/chassis_type; fi
  exec taskset -c "$cpus" setpriv --reuid 1000 --regid 1000 --clear-groups --inh-caps=+chown,+fowner,+dac_override --ambient-caps=+chown,+fowner,+dac_override /opt/farranest/farranest-agent
'
