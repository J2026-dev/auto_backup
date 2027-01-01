#!/usr/bin/env bash
# Only for the synthetic v2 database archive, whose hash is checked before use.
set -euo pipefail
[[ $# == 3 ]] || { echo 'Usage: cold-container.sh <cold-archive> <expected-manifest> <db-image>' >&2; exit 2; }
archive=$(realpath -- "$1")
manifest=$(realpath -- "$2")
image=$3
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
fixture=${MATRIX_DB_FIXTURE:-$here/../databases/fixture.py}
fixture=$(realpath -- "$fixture")
expected=$(awk '$2 == "database-cold.tar.gz" {print $1; n++} END {if(n != 1) exit 1}' "$manifest")
actual=$(sha256sum < "$archive")
[[ ${actual%% *} == "$expected" ]] || { echo 'Cold archive SHA-256 mismatch' >&2; exit 1; }
: "${DOCKER_HOST:?Point DOCKER_HOST at the isolated recovery engine}"
unset DOCKER_CONTEXT
docker --host "$DOCKER_HOST" run --rm --pull=never --network=none \
  --mount "type=bind,src=$archive,dst=/recovered.tar.gz,readonly" \
  --mount "type=bind,src=$fixture,dst=/db-src/fixture.py,readonly" \
  --mount "type=bind,src=$here/cold_verify.py,dst=/db-src/cold_verify.py,readonly" \
  "$image" bash -ec '
    umask 077
    prefix=/db-deps
    mkdir -p "$prefix/usr/lib/postgresql" "$prefix/usr/lib/mysql/plugin" "$prefix/usr/share/postgresql" "$prefix/usr/bin" "$prefix/usr/sbin"
    cp -a /usr/lib/postgresql/16 "$prefix/usr/lib/postgresql/"
    if test -d /usr/lib/mysql/plugin; then cp -a /usr/lib/mysql/plugin/. "$prefix/usr/lib/mysql/plugin/"; fi
    cp -a /usr/share/postgresql/16 "$prefix/usr/share/postgresql/"
    cp -a /usr/share/mysql "$prefix/usr/share/"
    cp -L /usr/bin/mariadb "$prefix/usr/bin/"
    cp -L /usr/sbin/mariadbd "$prefix/usr/sbin/"
    chmod -R a+rX "$prefix"
    install -d -m 0700 -o recovery-db -g recovery-db /verify /runner
    install -m 0400 -o recovery-db -g recovery-db /db-src/{fixture,cold_verify}.py /runner/
    tar --extract --gzip --file=/recovered.tar.gz --directory=/verify --no-same-owner
    chown -R -h recovery-db:recovery-db /verify
    runuser -u recovery-db -- python3 /runner/cold_verify.py --prefix "$prefix" --root /verify || {
      find /verify -maxdepth 1 -name "*.log" -type f -print -exec tail -12 {} \;
      exit 1
    }
  '
