#!/usr/bin/env bash
# Builds the server image, pushes it to ECR tagged with the current commit,
# and prints the command that rolls it out.
#   deploy/push.sh            (run from anywhere in the repository)
set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root/deploy/terraform"

if [[ -n $(git status --porcelain) ]]; then
  echo "Uncommitted changes: commit first so the image matches a commit." >&2
  exit 1
fi

repo=$(terraform output -raw ecr_repository_url)
region=$(echo "$repo" | cut -d. -f4)
tag=$(git rev-parse --short=12 HEAD)

aws ecr get-login-password --region "$region" |
  docker login --username AWS --password-stdin "${repo%%/*}"
docker buildx build --platform linux/arm64 -t "$repo:$tag" --push "$root"

echo
echo "Pushed $repo:$tag. Roll it out with:"
echo "  (cd deploy/terraform && terraform apply -var image_tag=$tag)"
