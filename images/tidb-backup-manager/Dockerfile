# Reuse only shush from the prebuilt tools image.
FROM ghcr.io/pingcap-qe/ci/tidb-operator_backup-manager-base:v2026.6.28-7-g6f649337@sha256:1f3e688a9067925a624a1a9d04e2df2ecaa4416021f0fa64cb41231249334b10 AS shush
FROM rclone/rclone:1.76.1@sha256:62dae32d3bf7a5d665b6bdb184ae8a154f94a4ef3481de0172d9f25768166134 AS rclone

FROM ghcr.io/pingcap-qe/bases/pingcap-base:v2026.12.20-1.g3dfd1a2@sha256:82b64397f4dad52171e0c64023b7772b56ac4d19288d619c7e594285cdac1960
# Backup scripts use the system shell and coreutils. Remove the unused BusyBox binary.
RUN dnf install -y ca-certificates 'bind-utils >= 32:9.16.23-40.el9_8.13' wget nc unzip \
    && dnf clean all \
    && rm -f /usr/bin/busybox
COPY --from=shush /usr/local/bin/shush /usr/local/bin/shush
COPY --from=rclone /usr/local/bin/rclone /usr/local/bin/rclone
RUN test -x /usr/local/bin/shush && /usr/local/bin/rclone version

ARG TARGETARCH
COPY --from=pingcap/tidb-lightning:v8.5.7 /tidb-lightning /tidb-lightning
COPY --from=pingcap/dumpling:v8.5.7 /dumpling /dumpling

COPY bin/${TARGETARCH}/tidb-backup-manager /tidb-backup-manager
COPY entrypoint.sh /entrypoint.sh


ENTRYPOINT ["/entrypoint.sh"]
