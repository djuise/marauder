#!/usr/bin/env bash
# Update the checked-out fork and rebuild the source-based Docker Compose stack.
# Run from any directory: /path/to/marauder/deploy/update.sh
set -euo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
compose_file="$repo_root/deploy/docker-compose.yml"
extras_compose_file="$repo_root/deploy/docker-compose.extras.yml"
env_file="${MARAUDER_ENV_FILE:-$repo_root/deploy/.env}"

if [[ ! -f "$env_file" ]]; then
  printf 'Missing environment file: %s\n' "$env_file" >&2
  exit 1
fi
if [[ "$(git -C "$repo_root" branch --show-current)" != master ]]; then
  printf 'Update requires the master branch.\n' >&2
  exit 1
fi
if [[ -n "$(git -C "$repo_root" status --porcelain)" ]]; then
  printf 'Working tree has local changes; commit or move them before updating.\n' >&2
  exit 1
fi
if ! docker compose version >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
  printf 'Docker Compose and a running Docker daemon are required.\n' >&2
  exit 1
fi

printf 'Pulling origin/master...\n'
git -C "$repo_root" pull --ff-only origin master

printf 'Rebuilding and starting Marauder...\n'
compose_args=(-f "$compose_file")
if [[ -f "$extras_compose_file" ]]; then
  compose_args+=(-f "$extras_compose_file")
fi
docker compose --project-directory "$repo_root/deploy" \
  --env-file "$env_file" "${compose_args[@]}" \
  up -d --build --wait

printf 'Marauder is up to date.\n'
