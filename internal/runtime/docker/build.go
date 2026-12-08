package docker

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Scripts baked into every instance image. State lives in /etc/cl-* so that
// credentials changed by resetPassword survive container restarts.
const (
	scriptSet = `#!/bin/sh
# cl-set: persist credentials from the environment (only variables that are set).
[ -n "${CL_USER+x}" ] && printf '%s' "$CL_USER" > /etc/cl-user
[ -n "${CL_PASSWORD+x}" ] && printf '%s' "$CL_PASSWORD" > /etc/cl-password
[ -n "${CL_SSH_KEYS+x}" ] && printf '%s\n' "$CL_SSH_KEYS" > /etc/cl-ssh-keys
exec /usr/local/bin/cl-apply
`
	scriptApply = `#!/bin/sh
# cl-apply: create the login user, set password and authorized_keys from /etc/cl-*.
set -e
U=root; [ -s /etc/cl-user ] && U=$(cat /etc/cl-user)
if [ "$U" != root ] && ! id "$U" >/dev/null 2>&1; then
  useradd -m -s /bin/bash "$U"
  mkdir -p /etc/sudoers.d
  echo "$U ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/cl-$U
  chmod 440 /etc/sudoers.d/cl-$U
fi
HOME_DIR=$(getent passwd "$U" | cut -d: -f6)
if [ -s /etc/cl-password ]; then
  printf '%s:%s\n' "$U" "$(cat /etc/cl-password)" | chpasswd
fi
if [ -s /etc/cl-ssh-keys ]; then
  mkdir -p "$HOME_DIR/.ssh"
  cp /etc/cl-ssh-keys "$HOME_DIR/.ssh/authorized_keys"
  chmod 700 "$HOME_DIR/.ssh"; chmod 600 "$HOME_DIR/.ssh/authorized_keys"
  chown -R "$U" "$HOME_DIR/.ssh"
fi
`
	scriptEntry = `#!/bin/sh
# Container entrypoint: configure login, start sshd, signal readiness, then
# run the NoCloud seed's user-data once in the background.
set -e
rm -f /run/cl-ready
# Give the instance its ContaLocal FQDN while keeping the short hostname. Docker
# owns the short-name line in /etc/hosts, so replace it with an FQDN line.
if [ -n "${CL_FQDN:-}" ]; then
  host=$(hostname)
  awk -v h="$host" 'NF && $2 != h {print}' /etc/hosts > /tmp/cl-hosts
  printf '127.0.1.1\t%s\t%s\n' "$CL_FQDN" "$host" >> /tmp/cl-hosts
  cat /tmp/cl-hosts > /etc/hosts
  rm -f /tmp/cl-hosts
fi
if [ -n "${CONTA_LOCAL_API_URL:-}" ]; then
  grep -q '^CONTA_LOCAL_API_URL=' /etc/environment 2>/dev/null || printf 'CONTA_LOCAL_API_URL=%s\n' "$CONTA_LOCAL_API_URL" >> /etc/environment
  mkdir -p /etc/profile.d
  printf 'export CONTA_LOCAL_API_URL=%s\n' "$CONTA_LOCAL_API_URL" > /etc/profile.d/contalocal.sh
fi
if [ -n "${CONTA_LOCAL_S3_URL:-}" ]; then
  grep -q '^CONTA_LOCAL_S3_URL=' /etc/environment 2>/dev/null || {
    printf 'CONTA_LOCAL_S3_URL=%s\n' "$CONTA_LOCAL_S3_URL" >> /etc/environment
    printf 'CONTA_LOCAL_S3_ACCESS_KEY=%s\n' "$CONTA_LOCAL_S3_ACCESS_KEY" >> /etc/environment
    printf 'CONTA_LOCAL_S3_SECRET_KEY=%s\n' "$CONTA_LOCAL_S3_SECRET_KEY" >> /etc/environment
    printf 'AWS_ENDPOINT_URL=%s\n' "$CONTA_LOCAL_S3_URL" >> /etc/environment
    printf 'AWS_ACCESS_KEY_ID=%s\n' "$CONTA_LOCAL_S3_ACCESS_KEY" >> /etc/environment
    printf 'AWS_SECRET_ACCESS_KEY=%s\n' "$CONTA_LOCAL_S3_SECRET_KEY" >> /etc/environment
    printf 'AWS_DEFAULT_REGION=us-east-1\n' >> /etc/environment
    printf 'AWS_S3_ADDRESSING_STYLE=path\n' >> /etc/environment
  }
  mkdir -p /etc/profile.d
  printf 'export CONTA_LOCAL_S3_URL=%s\nexport CONTA_LOCAL_S3_ACCESS_KEY=%s\nexport CONTA_LOCAL_S3_SECRET_KEY=%s\nexport AWS_ENDPOINT_URL=%s\nexport AWS_ACCESS_KEY_ID=%s\nexport AWS_SECRET_ACCESS_KEY=%s\nexport AWS_DEFAULT_REGION=us-east-1\nexport AWS_S3_ADDRESSING_STYLE=path\n' \
    "$CONTA_LOCAL_S3_URL" "$CONTA_LOCAL_S3_ACCESS_KEY" "$CONTA_LOCAL_S3_SECRET_KEY" "$CONTA_LOCAL_S3_URL" "$CONTA_LOCAL_S3_ACCESS_KEY" "$CONTA_LOCAL_S3_SECRET_KEY" > /etc/profile.d/contalocal-s3.sh
fi
if [ -n "${CONTA_LOCAL_S3_CA:-}" ]; then
  mkdir -p /usr/local/share/ca-certificates /etc/ssl/certs
  printf '%s\n' "$CONTA_LOCAL_S3_CA" > /usr/local/share/ca-certificates/contalocal-s3.crt
  if command -v update-ca-certificates >/dev/null 2>&1; then
    update-ca-certificates >/dev/null 2>&1 || true
  else
    cat /usr/local/share/ca-certificates/contalocal-s3.crt >> /etc/ssl/certs/ca-certificates.crt
  fi
  grep -q '^SSL_CERT_FILE=' /etc/environment 2>/dev/null || printf 'SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\nAWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nREQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nNODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt\n' >> /etc/environment
  mkdir -p /etc/profile.d
  printf 'export SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\nexport AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nexport REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nexport NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt\n' > /etc/profile.d/contalocal-s3-ca.sh
fi
[ -f /etc/cl-user ] || /usr/local/bin/cl-set
/usr/local/bin/cl-apply
if [ -x /usr/local/bin/cl-firewall-apply ]; then
  /usr/local/bin/cl-firewall-apply || echo "cl-firewall: apply failed" >&2
fi
mkdir -p /run/sshd /etc/ssh/sshd_config.d
printf 'PermitRootLogin yes\nPasswordAuthentication yes\n' > /etc/ssh/sshd_config.d/00-contalocal.conf
ssh-keygen -A >/dev/null
/usr/sbin/sshd -e
touch /run/cl-ready
if [ -s /var/lib/cloud/seed/nocloud/user-data ] && [ ! -f /var/lib/cloud/.contalocal-init-done ]; then
  /usr/local/bin/cl-init >>/var/log/contalocal-init.log 2>&1 &
fi
exec tail -f /dev/null
`
	scriptInit = `#!/bin/sh
# cl-init: run the NoCloud user-data once, then re-apply API credentials.
set -u
SEED=/var/lib/cloud/seed/nocloud
MARK=/var/lib/cloud/.contalocal-init-done
UD="$SEED/user-data"
[ -f "$MARK" ] && exit 0
mkdir -p /var/log /var/lib/cloud
if [ -s "$UD" ]; then
  first=$(head -n 1 "$UD" 2>/dev/null || true)
  case "$first" in
    '#!'*)
      echo "cl-init: running shell user-data"
      chmod +x "$UD" 2>/dev/null || true
      "$UD" || echo "cl-init: user-data exited $?"
      ;;
    *)
      if command -v cloud-init >/dev/null 2>&1; then
        echo "cl-init: running cloud-init"
        cloud-init init --local || echo "cl-init: init --local failed"
        cloud-init init || echo "cl-init: init failed"
        cloud-init modules --mode=config || echo "cl-init: config modules failed"
        cloud-init modules --mode=final || echo "cl-init: final modules failed"
      else
        echo "cl-init: cloud-init not installed; cannot process $first"
      fi
      ;;
  esac
else
  echo "cl-init: no user-data"
fi
touch "$MARK"
/usr/local/bin/cl-apply || echo "cl-init: cl-apply failed"
if [ -f /run/sshd.pid ]; then
  kill -HUP "$(cat /run/sshd.pid)" 2>/dev/null || true
else
  pkill -HUP sshd 2>/dev/null || true
fi
`
	scriptCloudCfg = `# ContaLocal-local NoCloud defaults. Keep cloud-init away from container
# networking/filesystems; the Docker engine owns those.
datasource_list: [ NoCloud ]
disable_root: false
ssh_pwauth: true
ssh_deletekeys: false
network: {config: disabled}
cloud_init_modules:
  - seed_random
  - bootcmd
  - write_files
  - set_hostname
  - update_hostname
  - users-groups
  - ssh
cloud_config_modules:
  - set_passwords
  - ssh_import_id
  - timezone
  - runcmd
cloud_final_modules:
  - package_update_upgrade_install
  - scripts_user
  - final_message
`
	// scriptSystemdEntry prepares the guest, then hands PID 1 to systemd. This
	// is the Floci-style "systemd guest" mode: a privileged container running a
	// real systemd from a cloud-style image.
	scriptSystemdEntry = `#!/bin/sh
set -e
rm -f /run/cl-ready
mkdir -p /run/sshd /run/lock /etc/ssh/sshd_config.d
host=$(hostname)
printf '%s\n' "$host" > /etc/hostname
if [ -n "${CL_FQDN:-}" ]; then
  awk -v h="$host" 'NF && $2 != h {print}' /etc/hosts > /tmp/cl-hosts
  printf '127.0.1.1\t%s\t%s\n' "$CL_FQDN" "$host" >> /tmp/cl-hosts
  cat /tmp/cl-hosts > /etc/hosts
  rm -f /tmp/cl-hosts
fi
if [ -n "${CONTA_LOCAL_API_URL:-}" ]; then
  grep -q '^CONTA_LOCAL_API_URL=' /etc/environment 2>/dev/null || printf 'CONTA_LOCAL_API_URL=%s\n' "$CONTA_LOCAL_API_URL" >> /etc/environment
  mkdir -p /etc/profile.d
  printf 'export CONTA_LOCAL_API_URL=%s\n' "$CONTA_LOCAL_API_URL" > /etc/profile.d/contalocal.sh
fi
if [ -n "${CONTA_LOCAL_S3_URL:-}" ]; then
  grep -q '^CONTA_LOCAL_S3_URL=' /etc/environment 2>/dev/null || {
    printf 'CONTA_LOCAL_S3_URL=%s\n' "$CONTA_LOCAL_S3_URL" >> /etc/environment
    printf 'CONTA_LOCAL_S3_ACCESS_KEY=%s\n' "$CONTA_LOCAL_S3_ACCESS_KEY" >> /etc/environment
    printf 'CONTA_LOCAL_S3_SECRET_KEY=%s\n' "$CONTA_LOCAL_S3_SECRET_KEY" >> /etc/environment
    printf 'AWS_ENDPOINT_URL=%s\n' "$CONTA_LOCAL_S3_URL" >> /etc/environment
    printf 'AWS_ACCESS_KEY_ID=%s\n' "$CONTA_LOCAL_S3_ACCESS_KEY" >> /etc/environment
    printf 'AWS_SECRET_ACCESS_KEY=%s\n' "$CONTA_LOCAL_S3_SECRET_KEY" >> /etc/environment
    printf 'AWS_DEFAULT_REGION=us-east-1\n' >> /etc/environment
    printf 'AWS_S3_ADDRESSING_STYLE=path\n' >> /etc/environment
  }
  mkdir -p /etc/profile.d
  printf 'export CONTA_LOCAL_S3_URL=%s\nexport CONTA_LOCAL_S3_ACCESS_KEY=%s\nexport CONTA_LOCAL_S3_SECRET_KEY=%s\nexport AWS_ENDPOINT_URL=%s\nexport AWS_ACCESS_KEY_ID=%s\nexport AWS_SECRET_ACCESS_KEY=%s\nexport AWS_DEFAULT_REGION=us-east-1\nexport AWS_S3_ADDRESSING_STYLE=path\n' \
    "$CONTA_LOCAL_S3_URL" "$CONTA_LOCAL_S3_ACCESS_KEY" "$CONTA_LOCAL_S3_SECRET_KEY" "$CONTA_LOCAL_S3_URL" "$CONTA_LOCAL_S3_ACCESS_KEY" "$CONTA_LOCAL_S3_SECRET_KEY" > /etc/profile.d/contalocal-s3.sh
fi
if [ -n "${CONTA_LOCAL_S3_CA:-}" ]; then
  mkdir -p /usr/local/share/ca-certificates /etc/ssl/certs
  printf '%s\n' "$CONTA_LOCAL_S3_CA" > /usr/local/share/ca-certificates/contalocal-s3.crt
  if command -v update-ca-certificates >/dev/null 2>&1; then
    update-ca-certificates >/dev/null 2>&1 || true
  else
    cat /usr/local/share/ca-certificates/contalocal-s3.crt >> /etc/ssl/certs/ca-certificates.crt
  fi
  grep -q '^SSL_CERT_FILE=' /etc/environment 2>/dev/null || printf 'SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\nAWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nREQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nNODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt\n' >> /etc/environment
  mkdir -p /etc/profile.d
  printf 'export SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\nexport AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nexport REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\nexport NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt\n' > /etc/profile.d/contalocal-s3-ca.sh
fi
[ -f /etc/cl-user ] || /usr/local/bin/cl-set
/usr/local/bin/cl-apply
ssh-keygen -A
printf 'PermitRootLogin yes\nPasswordAuthentication yes\n' > /etc/ssh/sshd_config.d/00-contalocal.conf
exec /sbin/init \
  systemd.mask=getty@.service \
  systemd.mask=autovt@.service \
  systemd.mask=console-getty.service \
  systemd.mask=container-getty@.service \
  systemd.mask=serial-getty@.service \
  systemd.mask=getty-static.service
`
	scriptReady = `#!/bin/sh
# cl-ready: touch the readiness marker once sshd is listening.
i=0
while [ "$i" -lt 100 ]; do
  if ss -H -ltn 2>/dev/null | grep -q ':22 '; then
    break
  fi
  i=$((i+1))
  sleep 0.1
done
touch /run/cl-ready
`
	scriptPost = `#!/bin/sh
# cl-post: after cloud-init, make the API's credentials win again.
/usr/local/bin/cl-apply || true
systemctl try-restart ssh.service 2>/dev/null || true
`
	unitReady = `[Unit]
Description=contalocal readiness marker
After=ssh.service
Wants=ssh.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/cl-ready

[Install]
WantedBy=multi-user.target
`
	unitPost = `[Unit]
Description=contalocal post-cloud-init credential restore
After=cloud-final.service
Wants=cloud-final.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/cl-post

[Install]
WantedBy=multi-user.target
`
	// unitFirewall applies the instance's inbound firewall before sshd starts.
	// The "-" prefix keeps a guest booting when the apply fails.
	unitFirewall = `[Unit]
Description=contalocal inbound firewall
Before=ssh.service
After=local-fs.target

[Service]
Type=oneshot
ExecStart=-/usr/local/bin/cl-firewall-apply
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
`
)

func aptBase(base string) bool {
	return strings.Contains(base, "ubuntu") || strings.Contains(base, "debian")
}

// installCommand installs sshd, sudo and cloud-init for the base's package manager.
func installCommand(base string) string {
	switch {
	case aptBase(base):
		return `RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends openssh-server sudo passwd ca-certificates cloud-init iptables && rm -rf /var/lib/apt/lists/*`
	case strings.Contains(base, "opensuse"):
		return `RUN zypper --non-interactive install openssh-server sudo shadow cloud-init iptables && zypper clean -a`
	case strings.Contains(base, "archlinux"):
		return `RUN pacman -Sy --noconfirm openssh sudo shadow cloud-init iptables && pacman -Scc --noconfirm`
	default:
		return `RUN dnf install -y openssh-server sudo passwd shadow-utils cloud-init iptables && dnf clean all`
	}
}

// dockerfile returns the Dockerfile for the lightweight container guest.
func dockerfile(base string) string {
	return fmt.Sprintf(`FROM %s
%s
COPY cl-set cl-apply cl-entrypoint cl-init cl-cloud-cfg /usr/local/bin/
RUN chmod 755 /usr/local/bin/cl-set /usr/local/bin/cl-apply /usr/local/bin/cl-entrypoint /usr/local/bin/cl-init
RUN mkdir -p /etc/cloud/cloud.cfg.d && cp /usr/local/bin/cl-cloud-cfg /etc/cloud/cloud.cfg.d/99-contalocal.cfg && chmod 644 /etc/cloud/cloud.cfg.d/99-contalocal.cfg
EXPOSE 22
ENTRYPOINT ["/usr/local/bin/cl-entrypoint"]
`, base, installCommand(base))
}

// dockerfileSystemd returns the Floci-style systemd guest Dockerfile. It runs
// systemd as PID 1, with cloud-init, sshd and a minimal cloud-image-like userland.
func dockerfileSystemd(base string) string {
	return fmt.Sprintf(`FROM %s
ENV container=docker DEBIAN_FRONTEND=noninteractive
# Keep package post-install scripts from trying to talk to a non-running systemd.
RUN printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d && chmod +x /usr/sbin/policy-rc.d
RUN apt-get update && apt-get install -y --no-install-recommends \
      systemd systemd-sysv cloud-init openssh-server sudo passwd dbus \
      iproute2 procps kmod ca-certificates tzdata iptables && \
    rm -rf /var/lib/apt/lists/* && rm -f /usr/sbin/policy-rc.d
COPY cl-set cl-apply cl-entrypoint-systemd cl-ready cl-post cl-cloud-cfg /usr/local/bin/
COPY cl-ready.service cl-post.service cl-firewall.service /etc/systemd/system/
RUN chmod 755 /usr/local/bin/cl-set /usr/local/bin/cl-apply /usr/local/bin/cl-entrypoint-systemd /usr/local/bin/cl-ready /usr/local/bin/cl-post
RUN mkdir -p /etc/cloud/cloud.cfg.d && cp /usr/local/bin/cl-cloud-cfg /etc/cloud/cloud.cfg.d/99-contalocal.cfg && chmod 644 /etc/cloud/cloud.cfg.d/99-contalocal.cfg
RUN mkdir -p /etc/ssh/sshd_config.d && printf 'PermitRootLogin yes\nPasswordAuthentication yes\n' > /etc/ssh/sshd_config.d/00-contalocal.conf
# Docker-in-Docker inside OrbStack/Colima cannot use overlay-on-overlay; vfs
# works everywhere and is enough for local labs. This is harmless if
# Docker is never installed in the guest.
RUN mkdir -p /etc/docker && printf '{"storage-driver":"vfs"}\n' > /etc/docker/daemon.json
# Link our units explicitly: "systemctl enable" in a container without a
# running systemd silently did nothing on Ubuntu 26.04, while it worked on
# 24.04. The symlink is the actual contract, so create it directly.
RUN mkdir -p /etc/systemd/system/multi-user.target.wants && \
    ln -sf /etc/systemd/system/cl-ready.service /etc/systemd/system/multi-user.target.wants/cl-ready.service && \
    ln -sf /etc/systemd/system/cl-post.service /etc/systemd/system/multi-user.target.wants/cl-post.service && \
    ln -sf /etc/systemd/system/cl-firewall.service /etc/systemd/system/multi-user.target.wants/cl-firewall.service
RUN systemctl enable ssh.service cloud-init.service cloud-config.service cloud-final.service cloud-init-local.service || true
RUN rm -f /etc/ssh/ssh_host_*
EXPOSE 22
STOPSIGNAL SIGRTMIN+3
ENTRYPOINT ["/usr/local/bin/cl-entrypoint-systemd"]
`, base)
}

func dockerfileFor(base string, systemd bool) string {
	if systemd {
		return dockerfileSystemd(base)
	}
	return dockerfile(base)
}

// imageTag derives a deterministic tag; changing the scripts or Dockerfile
// changes the tag and so triggers a rebuild.
func imageTag(base string) string { return imageTagFor(base, false) }

func imageTagFor(base string, systemd bool) string {
	scripts := scriptSet + scriptApply + scriptEntry + scriptInit + scriptCloudCfg
	if systemd {
		scripts = scriptSet + scriptApply + scriptSystemdEntry + scriptReady + scriptPost + scriptCloudCfg + unitReady + unitPost + unitFirewall
	}
	h := sha256.Sum256([]byte(dockerfileFor(base, systemd) + scripts))
	name := strings.NewReplacer(":", "-", "/", "-").Replace(base)
	suffix := ""
	if systemd {
		suffix = "-systemd"
	}
	return fmt.Sprintf("contalocal/%s%s:%s", name, suffix, hex.EncodeToString(h[:4]))
}

// buildContext packs the Dockerfile and scripts into a tar archive.
func buildContext(base string, systemd bool) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	files := []struct {
		name, body string
		mode       int64
	}{
		{"Dockerfile", dockerfileFor(base, systemd), 0o644},
		{"cl-set", scriptSet, 0o755},
		{"cl-apply", scriptApply, 0o755},
		{"cl-cloud-cfg", scriptCloudCfg, 0o644},
	}
	if systemd {
		files = append(files,
			struct {
				name, body string
				mode       int64
			}{"cl-entrypoint-systemd", scriptSystemdEntry, 0o755},
			struct {
				name, body string
				mode       int64
			}{"cl-ready", scriptReady, 0o755},
			struct {
				name, body string
				mode       int64
			}{"cl-post", scriptPost, 0o755},
			struct {
				name, body string
				mode       int64
			}{"cl-ready.service", unitReady, 0o644},
			struct {
				name, body string
				mode       int64
			}{"cl-post.service", unitPost, 0o644},
			struct {
				name, body string
				mode       int64
			}{"cl-firewall.service", unitFirewall, 0o644},
		)
	} else {
		files = append(files,
			struct {
				name, body string
				mode       int64
			}{"cl-entrypoint", scriptEntry, 0o755},
			struct {
				name, body string
				mode       int64
			}{"cl-init", scriptInit, 0o755},
		)
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			return nil, err
		}
	}
	return &buf, tw.Close()
}
