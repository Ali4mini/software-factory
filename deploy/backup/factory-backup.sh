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

  docker run --rm \
    -v "${dir}:/factory" \
    -v "${STAGING}:/out" \
    --entrypoint factory \
    "${IMAGE}" \
    backup --root /factory --out /out --project "${project}" --retain-days "${RETAIN_DAYS}"

  latest="$(ls -1t "${STAGING}/factory-backup-${project}-"*.tar.gz | head -n 1)"
  "${AWS_BIN}" s3 cp "${latest}" "${dest_prefix}/$(basename "${latest}")"

  cutoff="$(date -u -d "${RETAIN_DAYS} days ago" +%Y%m%dT%H%M%SZ)"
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
