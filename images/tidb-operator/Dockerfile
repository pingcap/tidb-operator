FROM ghcr.io/pingcap-qe/bases/pingcap-base:v2026.12.13-2.g9319e2c@sha256:eca36eac75053c8479bcc11f9c867815dae387aba39bc7eb71d0e0c32afa1337

ARG TARGETARCH
RUN dnf install -y tzdata bind-utils && dnf clean all
ADD bin/${TARGETARCH}/tidb-scheduler /usr/local/bin/tidb-scheduler
ADD bin/${TARGETARCH}/tidb-discovery /usr/local/bin/tidb-discovery
ADD bin/${TARGETARCH}/tidb-controller-manager /usr/local/bin/tidb-controller-manager
ADD bin/${TARGETARCH}/tidb-admission-webhook /usr/local/bin/tidb-admission-webhook
