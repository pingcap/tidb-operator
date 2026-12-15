#!/usr/bin/env bash
# Copyright 2024 PingCAP, Inc.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.


set -o errexit
set -o nounset
set -o pipefail

ROOT=$(cd $(dirname "${BASH_SOURCE[0]}")/../..; pwd -P)

source $ROOT/hack/lib/vars.sh

OUTPUT_DIR=$ROOT/_output
IMAGE_DIR=$OUTPUT_DIR/image
CACHE_DIR=$OUTPUT_DIR/cache

declare -A NEED_PREFIX
NEED_PREFIX["prestop-checker"]=1
NEED_PREFIX["resource-syncer"]=1

function image::build() {
    local targets=()
    local with_push=0
    while [[ $# -gt 0 ]]; do
        case $1 in
        --push)
            with_push=1
            shift
            ;;
        -*|--*)
            echo "Unknown option $1"
            exit 1
            ;;
        *)
            targets+=("$1") # save positional arg
            shift # past argument
            ;;
        esac
    done



    mkdir -p ${IMAGE_DIR}
    mkdir -p ${CACHE_DIR}

    local args=""
    if [[ -n "$V_PLATFORMS" ]]; then
        args="--platform $V_PLATFORMS"
    fi

    # Check if current builder's driver is 'docker-container'
    if [[ -n "${BUILDX_BUILDER:-}" ]]; then
      echo "using configured builder: ${BUILDX_BUILDER}"
    elif docker buildx ls | grep "*" | grep -q "docker-container"; then
      echo "'docker-container' exists, no need to execute the 'docker buildx create --use' command."
    else
      echo "'docker-container' does not exist, executing 'docker buildx create --use'..."
      # Upgrade tests reuse this builder for the baseline checkout, whose
      # Dockerfile may still pull the Go image directly from Docker Hub.
      if [[ "${CI:-}" == "true" ]]; then
        # Docker pulls the builder itself before BuildKit can use its mirrors.
        docker buildx create --use --driver docker-container \
          --driver-opt image=mirror.gcr.io/moby/buildkit:buildx-stable-1@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c \
          --buildkitd-config "$ROOT/image/buildkitd.toml"
      else
        docker buildx create --use
      fi
    fi


    for target in ${targets[@]}; do
        local image=${target}
        if [[ -n "${NEED_PREFIX[$target]+x}" ]]; then
            image=tidb-operator-${image}
        fi
        echo "build image ${image}"
        docker buildx build \
            --target $target \
            -o type=oci,dest=$IMAGE_DIR/${target}.tar \
            -t ${V_IMG_PROJECT}/${image}:${V_RELEASE} \
            --cache-from=type=local,src=${CACHE_DIR}/${image} \
            --cache-to=type=local,mode=max,dest=${CACHE_DIR}/${image}_tmp \
            --build-arg=TARGET="${target}" \
            $args \
            -f $ROOT/image/Dockerfile $ROOT

        # Local cache cannot be cleaned automatically
        # See https://github.com/moby/buildkit/issues/1896
        rm -rf ${CACHE_DIR}/${image}
        mv ${CACHE_DIR}/${image}_tmp ${CACHE_DIR}/${image}
    done


    case $V_IMG_HUB in
    kind)
        for target in ${targets[@]}; do
            if [[ $with_push -eq 1 ]]; then
                echo "load ${target} image into kind cluster"
                $V_KIND load image-archive $IMAGE_DIR/${target}.tar --name ${V_KIND_CLUSTER}
            fi
        done
        ;;
    *)
        echo "Unknown image hub: ${V_IMG_HUB}"
        echo "Please see ./hack/lib/vars.sh#V_IMG_HUB"
        return 1
        ;;
    esac
}

# Prepare tidb components' images for e2e tests.
function image:prepare() (
    # Keep cleanup local even when a caller installs its own EXIT trap.
    local tmp_dir
    tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/tidb-kind-images.XXXXXX") || return 1
    trap 'rm -rf -- "$tmp_dir"' EXIT

    local platform
    "$V_KIND" get kubeconfig --name "$V_KIND_CLUSTER" > "$tmp_dir/kubeconfig" || return 1
    # E2E uses a same-architecture cluster; read its platform rather than the host's.
    platform=$("$V_KUBECTL" --kubeconfig "$tmp_dir/kubeconfig" get nodes \
        -o 'jsonpath={range .items[*]}{.status.nodeInfo.operatingSystem}/{.status.nodeInfo.architecture}{"\n"}{end}' | sort -u) || return 1
    case "$platform" in
        linux/amd64|linux/arm64) ;;
        *) echo "Expected a nonempty, same-architecture Linux amd64/arm64 kind cluster; got '$platform'" >&2; return 1 ;;
    esac

    local api_versions driver_status save_platform=0
    api_versions=$(docker version --format '{{.Server.APIVersion}}') || return 1
    if [[ -n "${DOCKER_API_VERSION:-}" ]]; then
        api_versions+=$'\n'"$DOCKER_API_VERSION"
    fi
    driver_status=$(docker info --format '{{json .DriverStatus}}') || return 1
    if docker image save --help | grep -q -- '--platform' && \
        awk -F. 'NF != 2 || $1 !~ /^[0-9]+$/ || $2 !~ /^[0-9]+$/ || $1 < 1 || ($1 == 1 && $2 < 48) { exit 1 }' <<< "$api_versions"; then
        save_platform=1
    elif [[ "$driver_status" == *io.containerd.snapshotter.v1* ]]; then
        echo "Single-platform export with containerd image storage requires Docker client/server API 1.48+; check DOCKER_API_VERSION." >&2
        return 1
    fi

    echo "load tidb components' images into kind cluster"
    local component version image
    local -a save_args
    for component in pd tikv tidb tiflash; do
        for version in "$V_TIDB_CLUSTER_VERSION" "$V_TIDB_CLUSTER_VERSION_PREV"; do
            image="gcr.io/pingcap-public/dbaas/$component:$version"
            docker pull --platform "$platform" "$image" -q || return 1
            save_args=(--output "$tmp_dir/image.tar")
            if [[ "$save_platform" -eq 1 ]]; then
                save_args+=("--platform=$platform")
            fi
            # Classic stores keep one platform per tag; older APIs need no flag.
            docker image save "${save_args[@]}" "$image" || return 1
            "$V_KIND" load image-archive "$tmp_dir/image.tar" --name "$V_KIND_CLUSTER" || return 1
        done
    done
)
