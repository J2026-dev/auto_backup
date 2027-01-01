#!/usr/bin/env bash
# Application-level DR only: no guarantee for raw Docker data-root, storage
# driver layers, runtime state, networks, or unrelated containers and volumes.
set -euo pipefail

usage() { echo 'Usage: DOCKER_HOST=... bash docker_fixture.sh {seed|verify} <fixture-dir>' >&2; exit 2; }
die() { echo "docker_fixture: $*" >&2; exit 1; }
[[ $# == 2 && -n $2 && -n ${DOCKER_HOST:-} ]] || usage
case $1 in seed|verify) ;; *) usage ;; esac
dir=$2
base=busybox:1.37.0
unset DOCKER_CONTEXT
d() { docker --host "$DOCKER_HOST" "$@"; }
identity() { d image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$1"; }

scratch=$(mktemp -d "${TMPDIR:-/tmp}/docker-fixture.XXXXXXXXXXXX")
name=${scratch##*/}
data=$name-data
config=$name-config
containers=() volumes=() loaded=
cleanup() {
    local id
    for id in "${containers[@]}"; do d rm -f "$id" >/dev/null || :; done
    for id in "${volumes[@]}"; do
        if [[ $(d volume inspect -f '{{index .Labels "dr.fixture"}}' "$id") == "$name" ]]; then
            d volume rm "$id" >/dev/null || :
        fi
    done
    [[ -z $loaded ]] || d image rm --no-prune "$loaded" >/dev/null || :
    rm -f -- "$scratch/config.tar"
    rmdir -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

volume() {
    d volume create --label "dr.fixture=$name" "$1" >/dev/null
    [[ $(d volume inspect -f '{{index .Labels "dr.fixture"}}' "$1") == "$name" ]] || die "volume name collision: $1"
    volumes+=("$1")
}
run() {
    local stage=$1 cid
    shift
    cid=$(d create -i --name "$name-$stage" --label "dr.fixture=$name" \
        --pull=never --network=none --read-only "$@")
    containers+=("$cid")
    d start -ai "$cid"
    [[ $(d inspect -f '{{.State.Status}} {{.State.ExitCode}}' "$cid") == 'exited 0' ]] || die "$stage failed"
}

check_command() {
    cat <<'CHECK'
test -f /data/state
test ! -L /data/state
test "$(stat -c %a /data/state)" = 640
test "$(sha256sum </data/state)" = "$(printf 'counter=42\n' | sha256sum)"
test -f /config/app.conf
test ! -L /config/app.conf
test "$(stat -c %a /config/app.conf)" = 644
test "$(sha256sum </config/app.conf)" = "$(printf 'mode=fixture\n' | sha256sum)"
CHECK
}
compose() {
    cat <<'YAML'
services:
  app:
    image: "${DR_IMAGE:?set DR_IMAGE to the archived image ID}"
    pull_policy: never
    network_mode: none
    read_only: true
    volumes: ["data:/data:ro", "config:/config:ro"]
    command:
      - /bin/sh
      - -ec
      - |
YAML
    check_command | sed 's/^/        /'
    cat <<'YAML'
volumes:
  data:
    external: true
    name: "${DR_DATA:?set DR_DATA to the restored data volume}"
  config:
    external: true
    name: "${DR_CONFIG:?set DR_CONFIG to the staged config volume}"
YAML
}

if [[ $1 == seed ]]; then
    mkdir -p -- "$dir"
    shopt -s dotglob nullglob
    entries=("$dir"/*)
    ((${#entries[@]} == 0)) || die 'seed directory must be empty'
    d pull "$base"                 # Leave the official tag in the seed daemon cache.
    expected=$(identity "$base")
else
    expected=$(<"$dir/image.identity")
fi
[[ $expected =~ ^(sha256:[a-f0-9]{64})\ linux/[a-z0-9]+$ ]] || die 'invalid Linux image identity'
image=${BASH_REMATCH[1]}
data_mount="type=volume,src=$data,dst=/data,volume-nocopy"
config_mount="type=volume,src=$config,dst=/config,volume-nocopy"

if [[ $1 == seed ]]; then
    printf '%s\n' "$expected" > "$dir/image.identity"
    d image save "$image" > "$dir/image.tar"
    compose > "$dir/compose.yaml"
    printf 'mode=fixture\n' > "$dir/app.conf"
    chmod 644 -- "$dir/app.conf"
    volume "$data"
    run seed --mount "$data_mount" "$image" sh -ec '
        printf "counter=42\n" >/data/state
        chmod 640 /data/state
        tar -C /data -cf - state
    ' </dev/null > "$dir/data.tar"
    echo "Seeded $dir"
else
    compose | cmp -s -- - "$dir/compose.yaml" || die 'unexpected Compose configuration'
    [[ -f $dir/app.conf && ! -L $dir/app.conf ]] || die 'missing or invalid app.conf'
    tar -C "$dir" -cf "$scratch/config.tar" app.conf
    if d image inspect "$image" >/dev/null 2>&1; then die 'use a daemon without the fixture image'; fi
    d image load < "$dir/image.tar"
    loaded=$image
    [[ $(identity "$image") == "$expected" ]] || die 'loaded image identity or architecture mismatch'
    volume "$data"
    volume "$config"
    run restore-data --mount "$data_mount" "$image" sh -ec 'tar -xpf - -C /data' < "$dir/data.tar"
    # Stage the plain file over stdin; no client path needs to exist on the daemon host.
    run stage-config --mount "$config_mount" "$image" sh -ec 'tar -xpf - -C /config' < "$scratch/config.tar"
    # Run the exact Compose command without requiring the Compose plugin.
    run verify --mount "$data_mount,readonly" --mount "$config_mount,readonly" \
        "$image" /bin/sh -ec "$(check_command)" </dev/null
    echo "Verified $dir ($expected)"
fi
