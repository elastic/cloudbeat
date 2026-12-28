#!/usr/bin/env bash
# Samples host load while the k8s tests run: one tab-separated line per interval in <out-dir>/samples.tsv.
# Columns: epoch, load1, running/total tasks, cpu pressure avg10, io pressure avg10, MemAvailable MB, nproc.
# Runs until killed. Usage: k8s-load-sampler.sh <out-dir> [interval-seconds]
set -u

out_dir=${1:?usage: k8s-load-sampler.sh <out-dir> [interval-seconds]}
interval=${2:-5}
mkdir -p "$out_dir"
out="$out_dir/samples.tsv"
printf 'epoch\tload1\trunnable\tcpu_psi10\tio_psi10\tmem_avail_mb\tnproc\n' >"$out"

psi() {
    # avg10 of the "some" line of a pressure file, 0 when the kernel has no PSI.
    local f=$1
    if [ -r "$f" ]; then
        sed -n 's/^some .*avg10=\([0-9.]*\).*/\1/p' "$f"
    else
        echo 0
    fi
}

io_out="$out_dir/io-top.tsv"
printf 'epoch\tpid\tcomm\tread_mb\twrite_mb\n' >"$io_out"

io_top() {
    # The 8 processes with the most cumulative disk reads (MB since they started); diff snapshots to get rates.
    local epoch=$1
    sudo sh -c 'for d in /proc/[0-9]*; do
		if [ -r "$d/io" ]; then
			printf "%s\t%s\t%s\t%s\n" "${d#/proc/}" "$(cat "$d/comm" 2>/dev/null)" \
				"$(awk "/^read_bytes/ {print int(\$2/1048576)}" "$d/io")" "$(awk "/^write_bytes/ {print int(\$2/1048576)}" "$d/io")"
		fi
	done' 2>/dev/null | sort -t"$(printf '\t')" -k3,3nr | head -8 | awk -v e="$epoch" -F'\t' '{print e"\t"$0}' >>"$io_out"
}

n=0
while true; do
    read -r load1 _ _ tasks _ </proc/loadavg
    mem_kb=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo)
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
        "$(date +%s)" "$load1" "${tasks%%/*}" \
        "$(psi /proc/pressure/cpu)" "$(psi /proc/pressure/io)" \
        "$((mem_kb / 1024))" "$(nproc)" >>"$out"
    if [ $((n % 6)) -eq 0 ]; then
        io_top "$(date +%s)"
    fi
    n=$((n + 1))
    sleep "$interval"
done
