#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
OVERLAY="${1:-}"
PORT="${INFRA_TEST_PORT:-9297}"
NAME="infra-test-emulator-$PORT"
EMULATOR_DIR="$HOME/.aws/emulator/$PORT"
. "$HERE/emulator/version.env"

case "$(uname -m)" in
  x86_64 | amd64) ARCH=x86_64 ;;
  arm64 | aarch64) ARCH=aarch64 ;;
  *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
sha_var="EMULATOR_SHA256_$ARCH"

unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_PROFILE AWS_DEFAULT_PROFILE

WORK="$(mktemp -d)"
cleanup() {
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  docker run --rm --entrypoint rm -v "$WORK:/work" "$TERRAFORM_IMAGE" -rf /work/src
  rm -rf "$WORK"
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$1"; }

step "emulator $EMULATOR_VERSION ($ARCH)"
docker build -q -t "aws-emulator:$EMULATOR_VERSION" \
  --build-arg EMULATOR_VERSION="$EMULATOR_VERSION" --build-arg ARCH="$ARCH" --build-arg SHA256="${!sha_var}" \
  "$HERE/emulator" >/dev/null
mkdir -p "$HOME/.aws/emulator"
user_args=()
[ "$(uname -s)" = Linux ] && user_args=(--user "$(id -u):$(id -g)")
docker run -d --name "$NAME" ${user_args[@]+"${user_args[@]}"} --memory=2g --memory-swap=2g \
  -p "127.0.0.1:$PORT:$PORT" -e HOME="$HOME" -v "$HOME/.aws/emulator:$HOME/.aws/emulator" \
  "aws-emulator:$EMULATOR_VERSION" -p "$PORT" >/dev/null
for _ in $(seq 1 60); do
  curl -sf --cacert "$EMULATOR_DIR/ca.pem" "https://127.0.0.1:$PORT/__admin/health" >/dev/null 2>&1 && break
  sleep 1
done
curl -sf --cacert "$EMULATOR_DIR/ca.pem" "https://127.0.0.1:$PORT/__admin/health" >/dev/null

mkdir "$WORK/src"
cp -R "$HERE/." "$WORK/src"
[ -n "$OVERLAY" ] && cp -R "$OVERLAY/." "$WORK/src"
SRC="$WORK/src"
tf() {
  docker run --rm --network "container:$NAME" --entrypoint sh \
    -v "$EMULATOR_DIR:$EMULATOR_DIR:ro" -v "$SRC/terraform:/tf" \
    -e HOME=/tmp/home -e TF_IN_AUTOMATION=1 -e TF_INPUT=0 -e TF_CLI_ARGS=-no-color \
    -w "/tf/$1" "$TERRAFORM_IMAGE" -c "
      mkdir -p \$HOME
      echo '127.0.0.1 aws-emulator.test 000000000000.aws-emulator.test' >> /etc/hosts
      $2"
}
vars="-var emulator_dir=$EMULATOR_DIR -var emulator_endpoint=https://aws-emulator.test:$PORT"

step "terraform test (mocks)"
tf modules/backup-storage "terraform init -backend=false >/dev/null && terraform test"

step "terraform apply"
tf emulator "terraform init >/dev/null && terraform apply -auto-approve $vars"

step "terraform plan: no changes after apply"
tf emulator "terraform plan -detailed-exitcode $vars"

step "go tests as the module's roles"
tf emulator "terraform output -json" > "$WORK/outputs.json"
(
  export AWS_ENDPOINT_URL="https://127.0.0.1:$PORT"
  export AWS_SHARED_CREDENTIALS_FILE="$EMULATOR_DIR/emulator_credentials"
  export AWS_CONFIG_FILE="$EMULATOR_DIR/config"
  export AWS_CA_BUNDLE="$EMULATOR_DIR/ca.pem"
  export AWS_EC2_METADATA_DISABLED=true AWS_DISABLE_HOST_PREFIX_INJECTION=true
  export AWS_REGION=eu-central-1
  export INFRA_TEST_OUTPUTS="$WORK/outputs.json"
  go -C "$SRC" test -count=1 -v ./... | tee "$WORK/go-test.log"
)
if grep -q -- '--- SKIP' "$WORK/go-test.log"; then
  echo "go tests were skipped" >&2
  exit 1
fi

step "terraform destroy"
tf emulator "terraform destroy -auto-approve $vars"
