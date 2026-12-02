#!/bin/sh
# Starts dockerd inside a Chainguard Checks VM, for the tests that run
# Jellyfin, tuwunel and Home Assistant, and pulls their images.
set -eu

# The VM's root is overlayfs, which can't hold overlayfs's whiteouts, and its
# /tmp is too small for the images: docker gets an ext4 of its own.
truncate -s 12G /var/tmp/docker.img
mkfs.ext4 -q /var/tmp/docker.img
mkdir -p /var/lib/docker
mount -o loop /var/tmp/docker.img /var/lib/docker

# The check runs in a cgroup namespace, but /sys/fs/cgroup is mounted from
# outside it, where runc can't move processes. Mounted again from inside, it
# is the namespace's own; every process then leaves its root, so that
# containers' cgroups can have controllers.
mount -t cgroup2 cgroup2 /sys/fs/cgroup
mkdir -p /sys/fs/cgroup/init
xargs -rn1 </sys/fs/cgroup/cgroup.procs >/sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true
sed -e 's/ / +/g' -e 's/^/+/' </sys/fs/cgroup/cgroup.controllers >/sys/fs/cgroup/cgroup.subtree_control

dockerd >/tmp/dockerd.log 2>&1 &
for _ in $(seq 30); do
	docker info >/dev/null 2>&1 && break
	sleep 1
done
docker info >/dev/null || { cat /tmp/dockerd.log; exit 1; }

# Pulled once here, not by each test package at the same time, and again
# when a registry turns a pull away, as ghcr.io does when it rate limits.
for image in "$TUWUNEL_IMAGE" "$JELLYFIN_IMAGE" "$HOMEASSISTANT_IMAGE"; do
	for attempt in 1 2 3 4; do
		docker pull --quiet "$image" && break
		if [ "$attempt" = 4 ]; then
			tail -20 /tmp/dockerd.log
			exit 1
		fi
		sleep $((attempt * 10))
	done
done
