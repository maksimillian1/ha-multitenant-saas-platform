#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
env_file=${HAMSP_ENV_FILE:-$(cd "$SCRIPT_DIR/.." && pwd)/.env}

from_env_file() {
  [ -f "$env_file" ] || return 0
  sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?$1[[:space:]]*=[[:space:]]*//p" "$env_file" |
    tail -n 1 | tr -d '\r' | sed -E "s/^\"(.*)\"\$/\\1/; s/^'(.*)'\$/\\1/"
}

alerts=${ALERT_SLACK_WEBHOOK_URL:-$(from_env_file ALERT_SLACK_WEBHOOK_URL)}
alerts_test=${ALERT_SLACK_TEST_WEBHOOK_URL:-$(from_env_file ALERT_SLACK_TEST_WEBHOOK_URL)}

if [ -z "$alerts" ] && [ -z "$alerts_test" ]; then
  echo "Slack webhooks: none in the environment or $env_file; Alertmanager will not send alerts (prototype/README.md, \"Alerts\")."
  exit 0
fi

args=()
[ -n "$alerts" ] && args+=(--from-literal=webhook_url="$alerts")
[ -n "$alerts_test" ] && args+=(--from-literal=test_webhook_url="$alerts_test")

kubectl get namespace monitoring >/dev/null 2>&1 || kubectl create namespace monitoring >/dev/null
kubectl -n monitoring create secret generic alert-slack "${args[@]}" --dry-run=client -o yaml |
  kubectl apply --server-side --force-conflicts --field-manager=slack-secrets -f - >/dev/null
echo "Slack webhooks: Secret monitoring/alert-slack has$([ -n "$alerts" ] && echo ' webhook_url')$([ -n "$alerts_test" ] && echo ' test_webhook_url')."
