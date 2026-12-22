#!/usr/bin/env bash
set -euo pipefail

cd "$1"
rm -f publication-digest
if [[ $(jq '.files | length' index.json) == 0 ]]; then
  printf 'none\n' > publication-digest
  exit 0
fi

tag="${PWD##*/}"
ref="$PACKAGE:$tag"
if digest=$(oras resolve "$ref" 2>&1); then
  published=$(mktemp -d)
  trap 'rm -rf "$published"' EXIT
  oras pull "$PACKAGE@$digest" --output "$published"
  if ! cmp -s index.json "$published/index.json"; then
    printf 'Archive %s already exists with a different index. See %s@%s.\n' "$tag" "$PACKAGE" "$digest" >&2
    exit 1
  fi
  cp "$published/must-gather.tar.gz" must-gather.tar.gz
else
  case "$digest" in
    *"not found"*|*"MANIFEST_UNKNOWN"*) ;;
    *) printf '%s\n' "$digest" >&2; exit 1 ;;
  esac
  oras push "$ref" --annotation "org.opencontainers.image.source=https://github.com/$GITHUB_REPOSITORY" \
    must-gather.tar.gz:application/gzip index.json:application/json
  digest=$(oras resolve "$ref")
fi
printf '%s\n' "$digest" > publication-digest
