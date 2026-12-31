#!/usr/bin/env bash
# Server deployment entry point; delegates to deploy-center.sh so both
# scripts/deploy-server.sh and scripts/deploy-center.sh share one implementation.
set -Eeuo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
exec "$SCRIPT_DIR/deploy-center.sh" "$@"
