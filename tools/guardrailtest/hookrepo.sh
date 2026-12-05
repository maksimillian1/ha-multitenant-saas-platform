#!/usr/bin/env bash
# Clones $REPO into ./wt for one hook case. The guardrail files come from the
# working tree, so uncommitted changes to them are tested too.
set -euo pipefail
git clone -q --shared "$REPO" wt
cd wt
git config user.name guardrailtest
git config user.email guardrailtest@example.invalid
git config core.hooksPath /dev/null
for f in lefthook.yml .golangci.yml .claude/hooks/pre-commit.sh; do cp "$REPO/$f" "$f"; done
ln -s "$REPO/apps/admin/ui/app/node_modules" apps/admin/ui/app/node_modules
git add -A -- lefthook.yml .golangci.yml .claude/hooks/pre-commit.sh
git commit -q --allow-empty -m base
