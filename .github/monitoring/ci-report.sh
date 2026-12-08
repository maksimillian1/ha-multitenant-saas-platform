#!/usr/bin/env bash
set -euo pipefail
: "${GITHUB_REPOSITORY:?}" "${GITHUB_RUN_ID:?}" "${GITHUB_EVENT_NAME:?}" "${GITHUB_WORKFLOW:?}" "${HEAD_SHA:?}"
: "${CHANGE_TITLE:?}" "${CHANGE_URL:?}"
repo=$GITHUB_REPOSITORY

runs() {
  gh api "repos/$repo/actions/runs?head_sha=$HEAD_SHA&event=$GITHUB_EVENT_NAME&per_page=100" --jq "
    [.workflow_runs[] | select(.id != $GITHUB_RUN_ID and .name != \"$GITHUB_WORKFLOW\")]
    | group_by(.name) | map(max_by(.created_at))"
}

sleep "${SETTLE_SECONDS:-20}"
deadline=$((SECONDS + ${WAIT_SECONDS:-2700}))
while :; do
  pending=$(runs | jq '[.[] | select(.status != "completed")] | length')
  [ "$pending" -eq 0 ] && break
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "Still running after the wait: $pending workflow runs" >&2
    break
  fi
  sleep 20
done

jobs=$(runs | jq -r '.[] | "\(.id) \(.name)"' | while read -r id workflow; do
  gh api "repos/$repo/actions/runs/$id/jobs?per_page=100" --jq "
    .jobs[] | {workflow: \"$workflow\", name, url: .html_url, status, conclusion}"
done | jq -s 'sort_by(.workflow, .name)')

esc='gsub("&"; "&amp;") | gsub("<"; "&lt;") | gsub(">"; "&gt;")'
description=$(jq -r "
  .[] | select(.conclusion != \"skipped\")
  | (if .status != \"completed\" then \":hourglass_flowing_sand:\"
     elif .conclusion == \"success\" then \":white_check_mark:\"
     elif .conclusion == \"cancelled\" then \":no_entry_sign:\"
     else \":x:\" end)
    + \" <\(.url)|\(.workflow | $esc) / \(.name | $esc)>\"" <<<"$jobs")
verdict=$(jq -r '
  if any(.[]; .status == "completed" and (.conclusion | IN("success", "skipped", "neutral") | not)) then "failed"
  elif any(.[]; .status != "completed") then "still running"
  else "passed" end' <<<"$jobs")
title=$(jq -rn --arg t "$CHANGE_TITLE" "\$t | $esc")

printf '%s\n' "$description"
echo "CI $verdict"
ALERT_SUMMARY="CI $verdict: <$CHANGE_URL|$title> @ ${HEAD_SHA:0:7}" \
  ALERT_DESCRIPTION=${description:-No other workflow ran for this commit.} \
  exec "$(dirname "$0")/slack-delivery.sh"
