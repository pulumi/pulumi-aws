#!/usr/bin/env bash

set -euo pipefail

# Older CLIs bundle YAML and reject installing it as a language plugin.
version=$(pulumi version) || exit $?
if printf '%s\n' "$version" | awk -F '[.-]' '{ sub(/^v/, "", $1); exit !($1 > 3 || ($1 == 3 && ($2 > 280 || ($2 == 280 && $3 >= 0)))) }'; then
  pulumi plugin install language yaml
fi
