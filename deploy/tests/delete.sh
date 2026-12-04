#!/bin/bash
clustername=${1:-dev}
DIR=$(dirname "$0")
# `task tools-install` installs the pinned kind under /<TMP>/kind/<version>/,
# the same layout the CI runner uses. Fall back to PATH only when absent.
KIND_VERSION=$(sed -n 's/^ *KIND_VERSION: *//p' "$DIR/../../taskfile/.tools.yml" 2>/dev/null)
KIND_BIN=${KIND_BIN:-/"${TMP:-tmp}"/kind/$KIND_VERSION/kind}
if ! command -v "$KIND_BIN" >/dev/null 2>&1; then
  command -v kind >/dev/null 2>&1 || { echo >&2 "Kind not installed.  Aborting."; exit 1; }
  KIND_BIN=kind
  echo >&2 "using kind from PATH: $(command -v kind)"
fi

"$KIND_BIN" delete cluster --name $clustername
