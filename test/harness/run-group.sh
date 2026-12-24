#!/usr/bin/env bash
# Runs one group of the machine test: its lanes at the same time, the commands
# of a lane one after the other, each with a lab of its own (ADR 0008).
#
#   run-group.sh <group> <os>   needs GITHUB_WORKSPACE, GITHUB_SHA and RUNNER_TEMP
#   run-group.sh --list         group, lane, -run, -timeout and flags of every command
#
# shellcheck disable=SC2317 # table and trap call the functions by name
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

# table calls $1 with every command: group, lane, work directory, -timeout,
# -run ("-" for none, which leaves out the tests whose flag is not given) and
# the flags that not every test takes. An M12 lab has 8 GB of VMs and any other
# 6 GB, so the two M12 labs are in different groups.
table() {
  local m9='^TestM9System(DockerUpdateUninstall|DockerInstall|Needrestart)$'
  local m9rest='^TestM9System(Packages|UpgradeAndRepair|Reboot|DebianKernelAndDistroDocker)$'

  "$1" footprint a fp 70m '^TestFootprint$' -fp
  "$1" footprint b m12p 35m '^TestM12DigestProbe$' -m12 -dockerapi-test "$builds/dockerapi.test" -m12-record "$temp/m12-recordings"
  "$1" footprint b m12 115m '^TestM12$' -m12

  "$1" monitors a monitors 60m '^TestMonitors$' -monitors
  "$1" monitors b m13 70m '^TestM13$' -m13
  "$1" monitors b m5p 45m '^TestM5Pin$' -m5 -tslocal-test "$builds/tslocal.test"

  "$1" data a m12d 115m '^TestM12Databases$' -m12 -databases-test "$builds/databases.test"
  "$1" data b m11f 45m '^TestM11Footprint$' -m11

  "$1" system a m9 90m "$m9" -m9
  "$1" system b m9r 90m "$m9rest" -m9

  "$1" nftables a m14np 30m '^TestM14DockerNFTProbe$' -m14n
  "$1" nftables a m14n 70m '^TestM14DockerNFT$' -m14n
  "$1" nftables b m14nm 65m '^TestM14DockerNFTMemory$' -m14n

  "$1" networks a m14 50m '^TestM14(WireGuard|DNS)$' -m14 -m14d
  "$1" networks a m4 70m '^TestM4$' -m4 -dockerapi-test "$builds/dockerapi.test"
  "$1" networks b m14h 60m '^TestM14Headscale$' -m14h -derper "$derper"
  "$1" networks b m13p 30m '^TestM13BaselineProbe$' -m13 -m13-record "$temp/m13-recordings"
  "$1" networks b m11c 22m '^TestM11CredsProbe$' -m11

  "$1" core a m1 100m -
  "$1" core a m3 70m '^TestM3Firewall$' -m3
  "$1" core b m3d 70m '^TestM3Docker$' -m3
  "$1" core b m11x 30m '^TestM11Compat$' -m11
  "$1" core b m6n 50m '^TestM6NPM$' -m6n

  "$1" modules a m11 45m '^TestM11$' -m11
  "$1" modules a m5 70m '^TestM5Node$' -m5
  "$1" modules b m6c 40m '^TestM6Cloudflare$' -m6c
  "$1" modules b m6p 50m '^TestM6Panel$' -m6p
  "$1" modules b m7r 50m '^TestM7Restore$' -m7r
  "$1" modules b m10 40m '^TestM10$' -m10
  "$1" modules b upg 70m '^TestUpgradeMatrix$' -upg
  "$1" modules b m5d 40m '^TestM5DERP$' -m5d -derper "$derper"

  # Needs libguestfs and runs on ubuntu-24.04 alone, so it has a job of its own.
  "$1" xfs a xfs 40m '^TestM11SwapOnXfs$' -m11
}

# flags sets args to what a command passes after -args.
flags() {
  local dir=$1
  shift
  args=(-os "$os" "$@" -bin "$workspace/bin/darkpanel-linux-amd64" -m2 "$builds"
    -commit "$sha" -workdir "$temp/harness/$dir" -cache "$home/.cache/darkpanel-harness")
}

list() {
  local args
  flags "$3" "${@:6}"
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$5" "$4" "${args[*]}"
}

lane_name() {
  if [ "$1" = "$group" ]; then echo "$2"; fi
}

say() { printf '%s lane %s: %s\n' "$(date -u +%H:%M:%S)" "$lane" "$*"; }

# run is one command of the lane $lane. It gets a process group, so that a
# test which hit its -timeout leaves no VM behind for the next command, and its
# disks go when it ends: a lane would fill the runner's disk with them.
run() {
  [ "$1 $2" = "$group $lane" ] || return 0
  local dir=$3 timeout=$4 select=() args start=$SECONDS code took
  if [ "$5" != - ]; then select=(-run "$5"); fi
  flags "$dir" "${@:6}"
  say "start $dir, -run $5"
  go test -tags harness -timeout "$timeout" -v "${select[@]}" ./test/harness/ -args "${args[@]}" \
    </dev/null >>"$logs/lane-$lane.log" 2>&1 &
  child=$!
  wait "$child"
  code=$?
  kill -KILL -- "-$child" 2>/dev/null
  child=
  find "$temp/harness/$dir" -name '*.qcow2' -delete 2>/dev/null
  took=$((SECONDS - start))
  say "end $dir after $((took / 60))m$((took % 60))s, exit $code"
  if [ "$code" -ne 0 ]; then
    echo "$dir ended with exit $code" >>"$logs/lane-$lane.failed"
    failed=1
  fi
}

run_lane() {
  local child='' failed=0
  # Without monitor mode a background job stays in the script's process group.
  set -m
  trap 'if [ -n "$child" ]; then kill -TERM -- "-$child"; sleep 2; kill -KILL -- "-$child"; fi 2>/dev/null; exit 143' TERM
  table run
  exit "$failed"
}

# follow prints the output of lane $lane while its process $1 runs, each line
# with the lane's name, so that a runner that dies leaves what it had so far.
follow() {
  tail -n +1 -f -s 0.5 --pid="$1" "$logs/lane-$lane.log" 2>/dev/null | sed -u "s/^/[$lane] /"
}

report() {
  wait
  for lane in "${lanes[@]}"; do
    if [ -f "$logs/lane-$lane.failed" ]; then sed "s/^/::error::lane $lane: /" "$logs/lane-$lane.failed"; fi
  done
}

stop() {
  trap '' INT TERM
  echo "stopped: ending the lanes"
  kill -TERM "${pids[@]}" 2>/dev/null
  report
  exit 143
}

if [ "${1:-}" = --list ]; then
  # shellcheck disable=SC2016 # the list shows the names of the variables
  workspace='$GITHUB_WORKSPACE' sha='$GITHUB_SHA' temp='$RUNNER_TEMP' home='$HOME' os='$OS'
else
  if [ $# -ne 2 ]; then
    echo "usage: run-group.sh <group> <os> | --list" >&2
    exit 64
  fi
  group=$1 os=$2 workspace=$GITHUB_WORKSPACE sha=$GITHUB_SHA temp=$RUNNER_TEMP home=$HOME
fi
builds=$workspace/bin/harness
derper=$builds/derper-$(cat release/derper.version)-linux-amd64

if [ "$1" = --list ]; then
  table list
  exit
fi

mapfile -t lanes < <(table lane_name | sort -u)
if [ ${#lanes[@]} -eq 0 ]; then
  echo "run-group.sh: no group $group" >&2
  exit 64
fi
logs=$temp/harness
mkdir -p "$logs"
rm -f "$logs"/lane-*
pids=()
trap stop INT TERM
for lane in "${lanes[@]}"; do
  : >"$logs/lane-$lane.log"
  run_lane &
  pids+=($!)
  follow $! &
done
code=0
for pid in "${pids[@]}"; do
  wait "$pid" || code=1
done
report
exit "$code"
