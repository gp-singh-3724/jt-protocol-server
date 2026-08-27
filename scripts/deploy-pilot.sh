#!/usr/bin/env bash
#
# Build the platform, push it to ECR, and restart the pilot on it.
#
# Everything here reads its addresses from Terraform outputs rather than taking
# arguments, so a deploy cannot be pointed at the wrong environment by a typo.
#
#   scripts/deploy-pilot.sh              build, push, restart
#   scripts/deploy-pilot.sh --no-build   push an existing local image
#
# The instance is Graviton, so the image must be arm64. Building on an Intel
# machine needs buildx and --platform linux/arm64; this script checks rather
# than pushing an image that will fail to start with an exec format error
# nobody connects to the architecture.

set -euo pipefail
cd "$(dirname "$0")/.."

TF_DIR="${TF_DIR:-deploy/terraform/pilot}"
BUILD=1
[[ "${1:-}" == "--no-build" ]] && BUILD=0

need() { command -v "$1" >/dev/null || { echo "$1 is required" >&2; exit 1; }; }
need terraform
need docker
need aws

tf() { terraform -chdir="$TF_DIR" output -raw "$1" 2>/dev/null; }

REGISTRY=$(tf ecr_repository || true)
INSTANCE=$(tf instance_id || true)
REGION=$(tf region || echo ap-south-1)

if [[ -z "$REGISTRY" || -z "$INSTANCE" ]]; then
  cat >&2 <<'MSG'
No Terraform outputs. The infrastructure has to exist before anything can be
deployed onto it:

    cd deploy/terraform/pilot
    terraform init
    terraform apply
MSG
  exit 1
fi

TAG="${TAG:-$(git rev-parse --short HEAD)}"
echo "deploying $TAG to $REGISTRY"

if [[ "$BUILD" == 1 ]]; then
  # The platform's own gate: nothing ships that does not pass.
  echo "--- tests"
  make test >/dev/null

  echo "--- build (linux/arm64)"
  if docker buildx version >/dev/null 2>&1; then
    docker buildx build --platform linux/arm64 --load \
      -f deploy/docker/Dockerfile -t "jt-protocol-server:${TAG}" \
      --build-arg "VERSION=$TAG" .
  elif [[ "$(uname -m)" == "arm64" || "$(uname -m)" == "aarch64" ]]; then
    # No buildx, but this machine is already the target architecture.
    DOCKER_BUILDKIT=0 docker build \
      -f deploy/docker/Dockerfile -t "jt-protocol-server:${TAG}" \
      --build-arg "VERSION=$TAG" .
  else
    echo "buildx is required to build arm64 on $(uname -m)" >&2
    echo "install it, or build on an arm64 machine" >&2
    exit 1
  fi
fi

# Verify before pushing. An amd64 image on Graviton fails with "exec format
# error" from inside a container, which is a long way from the cause.
ARCH=$(docker image inspect "jt-protocol-server:${TAG}" --format '{{.Architecture}}')
if [[ "$ARCH" != "arm64" ]]; then
  echo "image is $ARCH; the pilot instance is arm64" >&2
  exit 1
fi

echo "--- push"
aws ecr get-login-password --region "$REGION" \
  | docker login --username AWS --password-stdin "${REGISTRY%%/*}"
docker tag "jt-protocol-server:${TAG}" "${REGISTRY}:${TAG}"
docker tag "jt-protocol-server:${TAG}" "${REGISTRY}:latest"
# Braced deliberately. Under zsh, "$REGISTRY:latest" applies the :l history
# modifier and pushes to a repository named "<repo>atest" — which fails with a
# "repository does not exist" error that says nothing about the cause. This
# script is bash, where that does not happen, and the habit is cheap.
docker push "${REGISTRY}:${TAG}"
docker push "${REGISTRY}:latest"

# The pull is here rather than in the systemd unit. A unit that pulls on every
# start makes a rollback impossible: retag a known-good image as :latest and
# restart, and the unit fetches the broken :latest straight back.
echo "--- pull and restart on $INSTANCE"
CMD_ID=$(aws ssm send-command \
  --region "$REGION" \
  --instance-ids "$INSTANCE" \
  --document-name "AWS-RunShellScript" \
  --comment "deploy $TAG" \
  --parameters 'commands=["/usr/local/bin/jt-ecr-login","docker compose -f /opt/jt/docker-compose.yml pull","systemctl restart jt.service","sleep 10","docker compose -f /opt/jt/docker-compose.yml ps"]' \
  --query 'Command.CommandId' --output text)

echo "waiting for the restart to finish"
aws ssm wait command-executed --region "$REGION" \
  --command-id "$CMD_ID" --instance-id "$INSTANCE" 2>/dev/null || true

aws ssm get-command-invocation --region "$REGION" \
  --command-id "$CMD_ID" --instance-id "$INSTANCE" \
  --query 'StandardOutputContent' --output text

echo
echo "deployed $TAG"
echo "  console  $(tf console_url)"
echo "  api      $(tf api_url)"
echo "  devices  $(tf device_endpoint)"
echo
echo "The console and API have no authentication of their own. They are"
echo "reachable only from admin_cidrs; check that is still your address."
