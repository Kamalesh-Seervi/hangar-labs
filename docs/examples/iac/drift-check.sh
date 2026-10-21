#!/usr/bin/env bash
# Detect drift: fail when infrastructure managed by OpenTofu/Terraform was
# changed outside it (a 'kubectl edit', a console click). Run it in CI on a
# schedule, or from cron against your lab.
#
#   ./drift-check.sh platform        # the project directory (default: .)
#
# Exit codes: 0 no drift, 4 drift found, anything else an error.
# Only attribute names are printed, never values: plans can hold secrets.
set -uo pipefail

dir="$(cd "${1:-.}" && pwd)" || exit 2
report="$(mktemp)"
trap 'rm -f "$report"' EXIT

hangar iac plan "$dir" --refresh-only --exit-code -o json >"$report"
status=$?

case $status in
0)
	echo "No drift in $dir."
	;;
4)
	echo "Drift in $dir:"
	jq -r '.drift[] | "  \(.action)\t\(.address)\t\((.attributes // []) | join(", "))"' "$report"
	echo "Review it with 'hangar iac plan', then either apply the configuration again"
	echo "or record the changes with 'tofu apply -refresh-only' (or terraform)."
	;;
*)
	echo "hangar iac plan failed with exit code $status" >&2
	;;
esac
exit "$status"
