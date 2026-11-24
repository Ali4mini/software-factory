#!/usr/bin/env bash
# Snapshot every project factory under FACTORY_ROOTS and ship the archives
# off-host. Secrets in .env are not part of the archive.
set -euo pipefail

ROOTS="${FACTORY_ROOTS:-/srv/factories}"
S3_BASE="${FACTORY_BACKUP_S3:?set FACTORY_BACKUP_S3 to s3://bucket/factory-backups}"
RETAIN_DAYS="${FACTORY_BACKUP_RETAIN_DAYS:-14}"
IMAGE="${FACTORY_IMAGE:-software-factory:latest}"
STAGING="${FACTORY_BACKUP_STAGING:-/var/tmp/factory-backups}"
AWS_BIN="${AWS_BIN:-aws}"

mkdir -p "${STAGING}"

if ! command -v "${AWS_BIN}" >/dev/null 2>&1; then
  echo "aws CLI not found (${AWS_BIN}); install it on the host so archives leave the machine" >&2
  exit 1
fi

shopt -s nullglob
found=0
for dir in "${ROOTS}"/*; do
  [ -f "${dir}/factory.yaml" ] || continue
  [ -f "${dir}/state/factory.db" ] || continue
  found=1
  project="$(basename "${dir}")"
  dest_prefix="${S3_BASE%/}/${project}"

  # Mount only the paths the archive reads. The project .env stays on the host.
  mounts=(-v "${dir}/factory.yaml:/factory/factory.yaml:ro" -v "${dir}/state:/factory/state:ro")
  if [ -f "${dir}/docker-compose.yml" ]; then
    mounts+=(-v "${dir}/docker-compose.yml:/factory/docker-compose.yml:ro")
  fi
  if [ -d "${dir}/.devcontainer" ]; then
    mounts+=(-v "${dir}/.devcontainer:/factory/.devcontainer:ro")
  fi
  docker run --rm \
    "${mounts[@]}" \
    -v "${STAGING}:/out" \
    --entrypoint factory \
    "${IMAGE}" \
    backup --root /factory --out /out --project "${project}" --retain-days "${RETAIN_DAYS}"

  latest="$(ls -1t "${STAGING}/factory-backup-${project}-"*.tar.gz | head -n 1)"
  "${AWS_BIN}" s3 cp "${latest}" "${dest_prefix}/$(basename "${latest}")"

  # Stamp names sort lexicographically in chronological order. GNU date is
  # typical on the dev server; python3 covers a host whose date is busybox.
  if cutoff="$(date -u -d "${RETAIN_DAYS} days ago" +%Y%m%dT%H%M%SZ 2>/dev/null)" && [ -n "${cutoff}" ]; then
    :
  elif command -v python3 >/dev/null 2>&1; then
    cutoff="$(RETAIN_DAYS="${RETAIN_DAYS}" python3 -c 'import datetime,os; d=int(os.environ["RETAIN_DAYS"]); print((datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(days=d)).strftime("%Y%m%dT%H%M%SZ"))')"
  else
    echo "factory-backup: need GNU date or python3 to prune archives older than ${RETAIN_DAYS} days" >&2
    exit 1
  fi
  "${AWS_BIN}" s3 ls "${dest_prefix}/" | awk '{print $4}' | while read -r name; do
    [ -n "${name}" ] || continue
    stamp="$(printf '%s' "${name}" | sed -n "s/^factory-backup-${project}-\\([0-9]\{8\}T[0-9]\{6\}Z\\)\\.tar\\.gz$/\\1/p")"
    if [ -n "${stamp}" ] && [[ "${stamp}" < "${cutoff}" ]]; then
      "${AWS_BIN}" s3 rm "${dest_prefix}/${name}"
    fi
  done
done

if [ "${found}" -eq 0 ]; then
  echo "no project factories with state/factory.db under ${ROOTS}" >&2
  exit 1
fi
