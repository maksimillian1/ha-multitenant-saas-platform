#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

if [ -z "${ALERT_SLACK_TEST_WEBHOOK_URL:-}" ] && [ -f .env ]; then
  ALERT_SLACK_TEST_WEBHOOK_URL=$(sed -n -E 's/^[[:space:]]*(export[[:space:]]+)?ALERT_SLACK_TEST_WEBHOOK_URL[[:space:]]*=[[:space:]]*//p' .env |
    tail -n 1 | tr -d '\r' | sed -E "s/^\"(.*)\"\$/\\1/; s/^'(.*)'\$/\\1/")
fi
: "${ALERT_SLACK_TEST_WEBHOOK_URL:?ALERT_SLACK_TEST_WEBHOOK_URL is not set, in the environment or in .env}"
test_id=${TEST_ID:-local-$(date +%s)}
summary=${ALERT_SUMMARY:-Test: Slack delivery ($test_id)}
description=${ALERT_DESCRIPTION:-Sent by .github/monitoring/slack-delivery.sh to check that Alertmanager reaches Slack.}
image=prom/alertmanager:v0.35.0
name=slack-delivery-$test_id
url=http://localhost:9093

work=$(mktemp -d)
trap 'docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
printf '%s' "$ALERT_SLACK_TEST_WEBHOOK_URL" >"$work/webhook_url"
chmod 0755 "$work"
chmod 0644 "$work/webhook_url"

docker run -d --name "$name" -p 9093:9093 \
  -v "$PWD/deploy/monitoring/alertmanager.yaml:/etc/alertmanager/alertmanager.yml:ro" \
  -v "$work:/etc/alertmanager/slack:ro" \
  "$image" --config.file=/etc/alertmanager/alertmanager.yml >/dev/null

for _ in $(seq 60); do
  curl -sf "$url/-/ready" >/dev/null && break
  sleep 1
done
curl -sf "$url/-/ready" >/dev/null || { docker logs "$name"; echo "Alertmanager is not ready" >&2; exit 1; }

sent() {
  curl -sf "$url/metrics" | awk '$1 == "alertmanager_notifications_total{integration=\"slack\"}" { n = $2 } END { print n + 0 }'
}
failed() {
  curl -sf "$url/metrics" | awk 'index($1, "alertmanager_notifications_failed_total{integration=\"slack\"") == 1 { n += $2 } END { print n + 0 }'
}
post() {
  jq -n --arg id "$test_id" --arg summary "$summary" --arg description "$1" --arg ends "${2:-}" '[{
    labels: {alertname: "SlackDeliveryTest", severity: "warning", test_id: $id},
    annotations: {summary: $summary, description: $description}
  } + (if $ends == "" then {} else {endsAt: $ends} end)]' |
    curl -sf -X POST -H 'Content-Type: application/json' "$url/api/v2/alerts" --data-binary @- >/dev/null
}
wait_sent() {
  local want=$1 deadline=$((SECONDS + $2))
  while [ "$(failed)" -gt 0 ] || [ "$(sent)" -lt "$want" ]; do
    if [ "$(failed)" -gt 0 ] || [ "$SECONDS" -ge "$deadline" ]; then
      docker logs "$name" 2>&1 | sed -E 's#hooks\.slack\.com/[^ "]*#hooks.slack.com/<redacted>#g' | tail -20
      echo "Slack notifications sent: $(sent) of $want, failed: $(failed)" >&2
      exit 1
    fi
    sleep 5
  done
}

base=$(sent)
post "$description"
wait_sent $((base + 1)) 120
echo "firing: Slack answered 200"

post "Slack delivery test: the firing message was delivered." "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
wait_sent $((base + 2)) 420
echo "resolved: Slack answered 200"

test "$(failed)" -eq 0
echo "Slack notifications sent: $(($(sent) - base)), failed: 0"
