#!/usr/bin/env bash
# Collects the state of a kind cluster for the post-mortem of a failed k8s integration test.
# Best effort: every command is allowed to fail, and the script always exits 0.
#
# Usage: k8s-diagnostics.sh <output-dir> [namespace] [kind-cluster-name]
set +e

out="${1:?output dir is required}"
ns="${2:-kube-system}"
cluster="${3:-kind-multi}"
ctx="kind-${cluster}"

mkdir -p "$out"

# run <file-name> <command...>: saves the command line and its output, with a timeout.
run() {
    local name="$1"
    shift
    {
        echo "# $*"
        timeout 120 "$@"
    } >"$out/$name.txt" 2>&1
}

# Host: resource pressure on the runner is a suspect for flaky cluster behaviour.
run host-memory free -m
run host-disk df -h
run host-uptime uptime
run host-dmesg sudo dmesg --ctime
run docker-ps docker ps -a
run docker-stats docker stats --no-stream

# Cluster state. These fail when the API server is down, which is itself a finding.
run nodes kubectl --context "$ctx" get nodes -o wide
run pods kubectl --context "$ctx" get pods -A -o wide
run events kubectl --context "$ctx" get events -A --sort-by=.lastTimestamp
run describe-nodes kubectl --context "$ctx" describe nodes
run describe-pods kubectl --context "$ctx" -n "$ns" describe pods

mkdir -p "$out/pod-logs"
for pod in $(kubectl --context "$ctx" -n "$ns" get pods -o name 2>/dev/null | sed 's|pod/||'); do
    run "pod-logs/$pod" kubectl --context "$ctx" -n "$ns" logs "$pod" --all-containers --tail=1000
    run "pod-logs/$pod.previous" kubectl --context "$ctx" -n "$ns" logs "$pod" --all-containers --previous --tail=1000
done

# Elasticsearch: is it healthy, and did the findings index get created at all?
es_pod="elasticsearch-master-0"
es() {
    local name="$1" path="$2"
    run "es-$name" kubectl --context "$ctx" -n "$ns" exec "$es_pod" -- curl -s "localhost:9200/$path"
}
es cluster-health "_cluster/health?pretty"
es indices "_cat/indices?v"
es data-streams "_data_stream?pretty"
es shards "_cat/shards?v"
es allocation-explain "_cluster/allocation/explain?pretty"
es findings-count "*findings*/_count?pretty"

# Full kind node logs (kubelet, containerd, static pods such as the API server).
run kind-export kind export logs "$out/kind-logs" --name "$cluster"

echo "diagnostics written to $out"
exit 0
