#!/bin/sh
# Install or update the OSAI chat stack: rootless Podman under the system user osaichat
# (home /var/lib/osaichat, subuid range, linger on), Postgres + stock Mattermost Team Edition
# in one pod, published on loopback only. See osai/README.md.
# Usage (as a sudo-capable admin, from a clean checkout): osai/deploy/install.sh bench|prod
#   prod needs outgoing mail settings once: OSAI_MAIL_ENV=/path/to/mail.env (see env/mail.example.env).
# Secrets are generated into /var/lib/osaichat/secrets (0600, osaichat) and never printed.
set -eu
env=${1:?bench or prod}
case "$env" in
  bench) port=18872 ;;
  prod)  port=8872 ;;
  *) echo "usage: $0 bench|prod" >&2; exit 2 ;;
esac
here=$(cd "$(dirname "$0")" && pwd)
. "$here/VERSIONS"
home=/var/lib/osaichat
uid=$(id -u osaichat)
asuser() { sudo -u osaichat XDG_RUNTIME_DIR=/run/user/$uid sh -c "cd $home && $1"; }
cd /

# Settings (no secrets): copied from the checkout.
sudo install -d -o osaichat -g osaichat -m 0755 "$home/deploy/$env"
sudo install -o osaichat -g osaichat -m 0644 "$here/env/common.env" "$here/env/$env.env" "$home/deploy/$env/"

# Secrets: created once, kept on later installs.
sudo install -d -o osaichat -g osaichat -m 0700 "$home/secrets"
db="$home/secrets/$env-db.env"
app="$home/secrets/$env-app.env"
if ! sudo test -e "$db"; then
  pw=$(openssl rand -hex 24)
  printf 'POSTGRES_USER=mmuser\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=mattermost\n' "$pw" | sudo install -o osaichat -g osaichat -m 0600 /dev/stdin "$db"
  printf 'MM_SQLSETTINGS_DATASOURCE=postgres://mmuser:%s@localhost:5432/mattermost?sslmode=disable&connect_timeout=10\n' "$pw" | sudo install -o osaichat -g osaichat -m 0600 /dev/stdin "$app"
  unset pw
fi
# Outgoing mail (password reset): operator-local settings + SMTP password, kept with the secrets.
mail="$home/secrets/$env-mail.env"
if [ -n "${OSAI_MAIL_ENV:-}" ]; then
  sudo install -o osaichat -g osaichat -m 0600 "$OSAI_MAIL_ENV" "$mail"
fi
mailfile=
if sudo test -e "$mail"; then
  mailfile="EnvironmentFile=$mail"
elif [ "$env" = prod ]; then
  echo "prod needs mail settings: rerun with OSAI_MAIL_ENV=<file like env/mail.example.env>" >&2; exit 1
fi

# Quadlet units.
q="$home/.config/containers/systemd"
sudo install -d -o osaichat -g osaichat -m 0755 "$home/.config" "$home/.config/containers" "$q"
put() { sudo install -o osaichat -g osaichat -m 0644 /dev/stdin "$q/$1"; }
put "osaichat-$env.pod" <<EOF
# OSAI chat ($env): Mattermost on 127.0.0.1:$port only; Postgres stays inside the pod.
[Unit]
Description=OSAI chat $env pod

[Pod]
PodName=osaichat-$env
PublishPort=127.0.0.1:$port:8065

[Install]
WantedBy=default.target
EOF
put "osaichat-$env-db.container" <<EOF
[Unit]
Description=OSAI chat $env Postgres

[Container]
ContainerName=osaichat-$env-db
Image=$PG_IMAGE
Pod=osaichat-$env.pod
EnvironmentFile=$db
Volume=osaichat-$env-pgdata:/var/lib/postgresql/data
PodmanArgs=--memory=2g --cpus=2

[Service]
Restart=always

[Install]
WantedBy=default.target
EOF
put "osaichat-$env-app.container" <<EOF
[Unit]
Description=OSAI chat $env Mattermost Team Edition (stock)
Requires=osaichat-$env-db.service
After=osaichat-$env-db.service

[Container]
ContainerName=osaichat-$env-app
Image=$MM_IMAGE
Pod=osaichat-$env.pod
EnvironmentFile=$home/deploy/$env/common.env
EnvironmentFile=$home/deploy/$env/$env.env
EnvironmentFile=$app
$mailfile
Volume=osaichat-$env-config:/mattermost/config
Volume=osaichat-$env-data:/mattermost/data
Volume=osaichat-$env-logs:/mattermost/logs
Volume=osaichat-$env-plugins:/mattermost/plugins
Volume=osaichat-$env-client-plugins:/mattermost/client/plugins
PodmanArgs=--memory=4g --cpus=4

[Service]
Restart=always
TimeoutStartSec=600

[Install]
WantedBy=default.target
EOF

asuser "systemctl --user daemon-reload && systemctl --user restart osaichat-$env-app.service"
for i in $(seq 1 120); do
  if curl -fsS "http://127.0.0.1:$port/api/v4/system/ping" 2>/dev/null | grep -q '"status":"OK"'; then
    echo "osaichat-$env up on 127.0.0.1:$port"; exit 0
  fi
  sleep 5
done
echo "osaichat-$env did not answer /api/v4/system/ping within 10 minutes" >&2
exit 1
