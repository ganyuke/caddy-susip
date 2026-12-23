#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"

go_command=(go)
if [[ -x /workspace/.mise/mise ]]; then
    go_command=(/workspace/.mise/mise exec -- go)
fi

caddy_module=github.com/caddyserver/caddy/v2
release_files=(go.mod go.sum .github/workflows/release.yml)
stable_version='^v([0-9]+)\.([0-9]+)\.([0-9]+)$'
workflow_pin='^(  CADDY_VERSION: )v[0-9]+\.[0-9]+\.[0-9]+$'

if ! git diff --quiet HEAD -- "${release_files[@]}" ||
   ! git diff --cached --quiet -- "${release_files[@]}"; then
    printf 'Commit or stash changes to the release files before bumping Caddy.\n' >&2
    exit 1
fi

current_version=$("${go_command[@]}" list -m -f '{{.Version}}' "$caddy_module")
latest_version=$("${go_command[@]}" list -m -f '{{.Version}}' "$caddy_module@latest")
if [[ $current_version == "$latest_version" ]]; then
    printf 'Caddy is already at %s.\n' "$latest_version"
    exit 0
fi

previous_tag=$(git tag --sort=-version:refname | awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/ && !found++')
if [[ ! $previous_tag =~ $stable_version ]]; then
    printf 'A version tag such as v0.1.0 is required.\n' >&2
    exit 1
fi
next_tag="v${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.$((10#${BASH_REMATCH[3]} + 1))"

if ! grep -Eq "$workflow_pin" .github/workflows/release.yml; then
    printf 'Could not find the Caddy version pin in the release workflow.\n' >&2
    exit 1
fi

"${go_command[@]}" get "$caddy_module@$latest_version"
"${go_command[@]}" mod tidy
sed -i -E "s/$workflow_pin/\1$latest_version/" .github/workflows/release.yml

message="chore: bump to caddy ${latest_version#v}"
git commit --only -m "$message" -- "${release_files[@]}"
git tag -s "$next_tag" -m "bump to caddy $latest_version"
printf 'Tagged %s.\n' "$next_tag"
