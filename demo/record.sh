#!/usr/bin/env bash
# Records demo.gif from the current source in a container without a network.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$tmp/recoup" .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$tmp/setup" ./demo/setup
cp demo/demo.tape "$tmp/"
cat > "$tmp/Dockerfile" <<'DOCKER'
FROM ghcr.io/charmbracelet/vhs:latest
RUN command -v git >/dev/null || (apt-get update && apt-get install -y --no-install-recommends git)
COPY recoup setup /usr/local/bin/
COPY demo.tape /vhs/
RUN chmod +x /usr/local/bin/recoup /usr/local/bin/setup
ENV HOME=/home/dev
WORKDIR /vhs
ENTRYPOINT ["/bin/bash", "-c", "mkdir -p /home/dev && setup /home/dev && vhs demo.tape >/dev/null && cat demo.gif"]
DOCKER
(cd "$tmp" && docker build -q -t recoup-demo .) >/dev/null
docker run --rm --network none recoup-demo > assets/demo.gif
