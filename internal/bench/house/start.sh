# The bench mounts /bench: the programs and the sockets.
set -eu
# A cgroup with processes of its own can't limit those below it, and the
# homelab's containers have memory limits.
cd /sys/fs/cgroup
mkdir -p house
for p in $(cat cgroup.procs); do echo "$p" >house/cgroup.procs 2>/dev/null || :; done
sed 's/^/+/; s/ / +/g' cgroup.controllers >cgroup.subtree_control
cd /
podman system service --time 0 unix:///bench/podman.sock &
while [ ! -S /bench/podman.sock ]; do sleep 0.1; done
# The hub runs outside, as another user, and refuses an agent that is root.
chmod 666 /bench/podman.sock
while [ ! -S /run/farranest/agent.sock ]; do sleep 0.1; done
chmod 666 /run/farranest/agent.sock
exec setpriv --reuid 1000 --regid 1000 --clear-groups /bench/bin/farranest-agent
