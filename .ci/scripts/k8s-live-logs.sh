#!/usr/bin/env bash
# Keeps a fresh copy of the elastic-agent / cloudbeat pod logs and the agent status while a k8s
# integration test runs. The tests delete the agent pods on teardown, so logs collected after a
# failure are already gone. Meant to run in the background; each file is only replaced by a
# complete new snapshot, so the last snapshot before a pod is deleted is kept.
#
# Usage: k8s-live-logs.sh <output-dir> <namespace> <kube-context> [interval-seconds]
set +e

out="${1:?output dir is required}"
ns="${2:?namespace is required}"
ctx="${3:?kube context is required}"
interval="${4:-10}"

mkdir -p "$out"

while true; do
    for pod in $(kubectl --context "$ctx" -n "$ns" get pods -o name 2>/dev/null | sed 's|pod/||' | grep -E 'elastic-agent|cloudbeat'); do
        if timeout 60 kubectl --context "$ctx" -n "$ns" logs "$pod" --all-containers --tail=-1 >"$out/$pod.log.tmp" 2>&1; then
            mv "$out/$pod.log.tmp" "$out/$pod.log"
        fi
        if timeout 30 kubectl --context "$ctx" -n "$ns" exec "$pod" -- elastic-agent status --output=full >"$out/$pod.status.tmp" 2>&1; then
            mv "$out/$pod.status.tmp" "$out/$pod.status.txt"
        fi
        rm -f "$out/$pod.log.tmp" "$out/$pod.status.tmp"
    done
    sleep "$interval"
done
