#!/usr/bin/env bash
set -euo pipefail

host="${DEPLOY_HOST:-}"
tag="${DEPLOY_TAG:-zamazka:dev}"
platform="${DEPLOY_PLATFORM:-linux/amd64}"
use_sudo="${DEPLOY_SUDO:-0}"
remote_build="${DEPLOY_REMOTE_BUILD:-0}"
app_version="${APP_VERSION:-dev}"
build_date="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"

is_truthy() { [[ "$1" == "1" || "$1" == "true" || "$1" == "yes" ]]; }

if [[ -z "${host}" ]]; then
    cat >&2 <<'EOF'
error: DEPLOY_HOST is not set. Create mise.local.toml (gitignored):

[env]
DEPLOY_HOST = "my-nas"
DEPLOY_REMOTE_BUILD = "1"
DEPLOY_SUDO = "0"
EOF
    exit 1
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "${script_dir}/.."

if is_truthy "${remote_build}"; then
    COPYFILE_DISABLE=1 tar -czf - --exclude='._*' --exclude='.DS_Store' Dockerfile .dockerignore docker go.mod go.sum cmd internal \
        | ssh "${host}" 'rm -rf "$HOME/zamazka-build" && mkdir -p "$HOME/zamazka-build" && tar -xzf - -C "$HOME/zamazka-build"'
    printf -v q_tag '%q' "${tag}"
    printf -v q_ver '%q' "${app_version}"
    printf -v q_date '%q' "${build_date}"
    if is_truthy "${use_sudo}"; then
        ssh -t "${host}" "sudo DOCKER_BUILDKIT=1 docker build --build-arg APP_VERSION=${q_ver} --build-arg BUILD_DATE=${q_date} -t ${q_tag} \"\$HOME/zamazka-build\""
    else
        ssh "${host}" "DOCKER_BUILDKIT=1 docker build --build-arg APP_VERSION=${q_ver} --build-arg BUILD_DATE=${q_date} -t ${q_tag} \"\$HOME/zamazka-build\""
    fi
    exit 0
fi

docker buildx build --platform "${platform}" --load --build-arg "APP_VERSION=${app_version}" --build-arg "BUILD_DATE=${build_date}" -t "${tag}" .

if is_truthy "${use_sudo}"; then
    tmp_archive="$(mktemp "${TMPDIR:-/tmp}/zamazka-dev.XXXXXX")"
    remote_archive="/tmp/zamazka-dev-$$.tar.gz"
    trap 'rm -f "${tmp_archive}"' EXIT
    docker save "${tag}" | gzip > "${tmp_archive}"
    scp "${tmp_archive}" "${host}:${remote_archive}"
    ssh -t "${host}" "sudo docker load -i '${remote_archive}' && rm -f '${remote_archive}'"
else
    docker save "${tag}" | gzip | ssh "${host}" "gunzip | docker load"
fi
