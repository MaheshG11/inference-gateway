#!/usr/bin/env bash
# Installs Prometheus and Grafana for the current user (no root) and runs them
# as systemd user services, using the config in this directory. Linux amd64.
# Safe to run again, for example after moving the repo or changing a version.
set -euo pipefail

PROM_VERSION=3.17.0
PROM_URL=https://github.com/prometheus/prometheus/releases/download/v$PROM_VERSION/prometheus-$PROM_VERSION.linux-amd64.tar.gz
PROM_SHA256=9a73a05033c76ccec9dba2285eabdd897d347186908fa79417356f915fdb9427
GRAFANA_VERSION=13.4.1
GRAFANA_URL=https://dl.grafana.com/grafana/release/$GRAFANA_VERSION/grafana_${GRAFANA_VERSION}_50820429376_linux_amd64.tar.gz
GRAFANA_SHA256=b5b19a018c5cd20bb94b6fdbe248a1572a04a51b060e9cf4ee16275ccc8f32ba

[ "$(uname -sm)" = "Linux x86_64" ] || { echo "only Linux x86_64 is supported" >&2; exit 1; }

DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
OPT=$HOME/.local/opt
DATA=${XDG_DATA_HOME:-$HOME/.local/share}/inference-gateway
UNITS=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
mkdir -p "$OPT" "$DATA/prometheus" "$DATA/grafana" "$UNITS"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

install_tarball() { # name-version url sha256
  local dest=$OPT/$1
  [ -d "$dest" ] && { echo "$1 already installed"; return; }
  echo "downloading $1"
  curl -fsSL --retry 3 -o "$TMP/$1.tar.gz" "$2"
  echo "$3  $TMP/$1.tar.gz" | sha256sum --check --quiet
  mkdir "$TMP/$1"
  tar -xzf "$TMP/$1.tar.gz" -C "$TMP/$1" --strip-components=1
  mv "$TMP/$1" "$dest"
}
install_tarball "prometheus-$PROM_VERSION" "$PROM_URL" "$PROM_SHA256"
install_tarball "grafana-$GRAFANA_VERSION" "$GRAFANA_URL" "$GRAFANA_SHA256"

"$OPT/prometheus-$PROM_VERSION/promtool" check config "$DIR/prometheus.yml"

for unit in prometheus grafana; do
  sed -e "s|@OPT@|$OPT|g" -e "s|@DATA@|$DATA|g" -e "s|@DIR@|$DIR|g" \
      -e "s|@PROM_VERSION@|$PROM_VERSION|g" -e "s|@GRAFANA_VERSION@|$GRAFANA_VERSION|g" \
      "$DIR/systemd/$unit.service" > "$UNITS/$unit.service"
done
systemctl --user daemon-reload
systemctl --user enable prometheus grafana
systemctl --user restart prometheus grafana

wait_for() { # name url
  for _ in $(seq 60); do
    curl -fs -o /dev/null "$2" && { echo "$1 is up"; return; }
    sleep 1
  done
  echo "$1 did not start; see: journalctl --user -u ${1,,}" >&2
  exit 1
}
wait_for Prometheus http://127.0.0.1:9090/-/ready
wait_for Grafana http://127.0.0.1:3000/api/health
