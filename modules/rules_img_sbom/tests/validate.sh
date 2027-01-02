#!/usr/bin/env bash
set -euo pipefail

cyclonedx="$1"
spdx_jar="$2"
shift 2

for sbom in "$@"; do
    case "$sbom" in
        *.cdx.json)
            "$cyclonedx" validate --input-file "$sbom" --input-format json --input-version v1_6 --fail-on-errors
            ;;
        *.spdx.json)
            java -Dorg.spdx.useJARLicenseInfoOnly=true -jar "$spdx_jar" Verify "$sbom"
            ;;
        *) echo "Unexpected SBOM $sbom" >&2; exit 1 ;;
    esac
done
