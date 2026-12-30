#!/usr/bin/env bash
# Sourced by bonanza_test_runner.sh. The upstream demo assumes a persistent
# installation. Give each test its own sockets, storage, home and FUSE mount.

start_service() {
    local service=$1 config=$2
    local name="$service${3:-}"
    local file="$STATE_PATH/$name.jsonnet"
    printf "local base = import 'demo/%s.jsonnet'; base + %s\n" "$service" "$config" > "$file"
    "$bonanza_dir/$service" "$file" > "$STATE_PATH/$name.log" 2>&1 &
    services+=("$!")
}

wait_for_service() {
    local pid deadline=$((SECONDS + 30))
    until "$@"; do
        for pid in "${services[@]}"; do
            if ! kill -0 "$pid" 2>/dev/null; then
                echo "Bonanza service exited while waiting for $*" >&2
                return 1
            fi
        done
        if (( SECONDS >= deadline )); then
            echo "Timed out waiting for $*" >&2
            return 1
        fi
        sleep 0.1
    done
}

stop_cluster() {
    local status=$?
    trap - EXIT INT TERM
    set +e
    # Workers disconnect from the scheduler on shutdown. Keep the scheduler
    # and storage alive until then, and bound cleanup if a service has died.
    if (( ${#workers[@]} )); then
        kill "${workers[@]}" 2>/dev/null
        for _ in {1..30}; do
            kill -0 "${workers[@]}" 2>/dev/null || break
            sleep 0.1
        done
    fi
    if (( ${#services[@]} )); then
        kill "${services[@]}" 2>/dev/null
        for _ in {1..20}; do
            kill -0 "${services[@]}" 2>/dev/null || break
            sleep 0.1
        done
        kill -KILL "${services[@]}" 2>/dev/null
        wait
    fi
    if (( status != 0 )); then
        tail -n 40 "$STATE_PATH"/*.log >&2
    fi
    if grep -Fq " $mount_dir " /proc/self/mountinfo; then
        fusermount3 -uz "$mount_dir" || exit 1
    fi
    rm -rf -- "$STATE_PATH"
    exit "$status"
}

start_cluster() {
    local bonanza_dir=$1
    if [[ ! -x "$bonanza_dir/bonanza_worker" ]]; then
        echo "The managed Bonanza worker requires Linux amd64 or arm64. Set BONANZA_BAZELRC to use an external cluster." >&2
        exit 1
    fi
    if [[ ! -r /dev/fuse || ! -w /dev/fuse ]] || ! command -v fusermount3 >/dev/null; then
        echo "Bonanza requires a usable /dev/fuse and fusermount3. See HACKING.md." >&2
        exit 1
    fi

    # Bazel's TEST_TMPDIR is often longer than the Unix socket path limit.
    STATE_PATH=$(mktemp -d /tmp/rules-img-bonanza.XXXXXXXX)
    mount_dir="$STATE_PATH/bonanza_worker_mount"
    services=()
    workers=()
    trap stop_cluster EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    export STATE_PATH OS=Linux HOSTNAME=localhost HOME="$STATE_PATH/home"
    USER_ID=$(id -u)
    GROUP_ID=$(id -g)
    export USER_ID GROUP_ID NCPU=2
    mkdir "$HOME" "$mount_dir"
    ln -s "$bonanza_dir/demo" "$STATE_PATH/demo"

    # One shard per replica is enough for a single build. Disable all demo
    # HTTP listeners. Only Unix sockets inside the private directory remain.
    local replica
    for replica in a b; do
        mkdir -p "$STATE_PATH/bonanza_storage_shard_${replica}0/persistent_state"
        REPLICA=$replica SHARD=0 start_service bonanza_storage_shard '{}' "$replica"
        wait_for_service test -S "$STATE_PATH/bonanza_storage_shard_${replica}0.sock"
    done
    start_service bonanza_storage_frontend '{
        global: {},
        shardsReplicaA: { "0": base.shardsReplicaA["0"] },
        shardsReplicaB: { "0": base.shardsReplicaB["0"] },
    }'
    wait_for_service test -S "$STATE_PATH/bonanza_storage_frontend.sock"
    # Allow the workers time to register, but fail quickly if one never joins.
    start_service bonanza_scheduler '{ global: {}, platformQueueWithNoWorkersTimeout: "30s" }'
    wait_for_service test -S "$STATE_PATH/bonanza_scheduler_clients.sock"
    wait_for_service test -S "$STATE_PATH/bonanza_scheduler_workers.sock"
    start_service bb_runner '{}'
    wait_for_service test -S "$STATE_PATH/bb_runner.sock"
    start_service bonanza_worker '{ global: {} }'
    workers+=("$!")
    wait_for_service mountpoint -q "$mount_dir"
    start_service bonanza_fetcher '{ global: {}, httpClient: { proxyFromEnvironment: {} } }'
    workers+=("$!")
    start_service bonanza_builder '{ global: {} }'
    workers+=("$!")

    # The public keys identify the upstream demo's builder, fetcher and worker.
    local worker_key=MCowBQYDK2VuAyEAM6QayAzb9lMiEsUBmrMV3ICThaM5NLGv0QnyC3H9hWw=
    local arch
    arch=$(uname -m)
    local cpu=$arch
    if [[ "$arch" == x86_64 ]]; then arch=amd64; fi
    mkdir bonanza_platform
    cat > bonanza_platform/BUILD.bazel <<PLATFORM
platform(
    name = "host",
    constraint_values = ["@platforms//cpu:$cpu", "@platforms//os:linux"],
    exec_properties = {"pkix_public_key": "$worker_key"},
    visibility = ["//visibility:public"],
)
PLATFORM
    if ! grep -q 'bazel_dep(name = "platforms"' MODULE.bazel; then
        echo 'bazel_dep(name = "platforms", version = "1.1.0")' >> MODULE.bazel
    fi
    echo 'register_execution_platforms("//bonanza_platform:host")' >> MODULE.bazel

    BONANZA_BAZELRC="$STATE_PATH/bonanza.bazelrc"
    cat > "$BONANZA_BAZELRC" <<RC
common:bonanza --remote_cache=unix://$STATE_PATH/bonanza_storage_frontend.sock
common:bonanza --remote_executor=unix://$STATE_PATH/bonanza_scheduler_clients.sock
common:bonanza --remote_encryption_seed=$(head -c 32 /dev/urandom | base64)
common:bonanza --remote_executor_builder_pkix_public_key=MCowBQYDK2VuAyEAE+onXE9lGj+1ykKMdYJ7ORbbGvDg6mXwX9H90afmdDI=
common:bonanza --remote_executor_fetcher_pkix_public_key=MCowBQYDK2VuAyEA4TFZl07r2DStbhdLuI3C6zU36syOXo0K9WXFOthelW4=
common:bonanza --remote_executor_client_private_key=$STATE_PATH/demo/bonanza_bazel.key.pem
common:bonanza --remote_executor_client_certificate_chain=$STATE_PATH/demo/bonanza_bazel.cert.pem
common:bonanza --repo_platform=local
common:bonanza --repo_platform_exec_pkix_public_key=local=$worker_key
common:bonanza --repo_platform_os_arch=local=$arch
common:bonanza --repo_platform_os_name=local=linux
common:bonanza --repo_strategy=local
common:bonanza --repo_env=PATH=/usr/local/bin:/usr/bin:/bin
common:bonanza --repo_env=DO_NOT_TRACK=1
build:bonanza --host_platform=//bonanza_platform:host
RC
}
