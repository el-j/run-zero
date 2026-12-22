# shellcheck shell=bash
# Points an unpacked Actions runner at run-zero's local actions/cache server.
# Sourced by start.sh and inlined into the bootstrap of VM runners.
#
# The runner overwrites ACTIONS_RESULTS_URL with GitHub's address for every job, so
# setting it is not enough: the variable name inside Runner.Worker.dll is changed to
# a same-length dummy, and the value exported here survives. This is the binary patch
# documented at https://gha-cache-server.falcondev.io/getting-started#binary-patch.
# The server forwards everything but caches (e.g. artifacts) to GitHub.

# runzero_cache_rename <runner dir> <from> <to>: renames the variable in the worker;
# fails when <from> is not there.
runzero_cache_rename() {
  RZ_FROM="$2" RZ_TO="$3" perl -e '
    my $f = "$ARGV[0]/bin/Runner.Worker.dll";
    my ($from, $to) = map { join "", map { "$_\0" } split // } @ENV{"RZ_FROM", "RZ_TO"};
    open my $in, "<:raw", $f or exit 1;
    local $/; my $d = <$in>; close $in;
    $d =~ s/\Q$from\E/$to/g or exit 1;
    open my $out, ">:raw", "$f.runzero" or exit 1;
    print $out $d; close $out or exit 1;
    rename "$f.runzero", $f or exit 1;
  ' "$1"
}

runzero_cache_alive() {
  [ "$(curl -fsS --noproxy '*' --connect-timeout 2 --max-time 5 "$@" 2>/dev/null)" = "healthy" ]
}

# runzero_cache_map_host <host> <port> <health url>: when the host name does not
# resolve here, finds the server on this machine or the default gateway (the host,
# as seen from a VM) and adds a hosts entry. The name has to stay the same because
# the server puts it into its upload and download URLs.
runzero_cache_map_host() {
  local hosts="${RUNZERO_HOSTS_FILE:-/etc/hosts}" mark="# runzero-actions-cache" ip rest
  for ip in 127.0.0.1 $(ip route show default 2>/dev/null | awk '{ print $3; exit }') \
    $(route -n get default 2>/dev/null | awk '/gateway:/ { print $2 }'); do
    runzero_cache_alive --resolve "$1:$2:$ip" "$3" || continue
    rest="$(grep -v "$mark" "$hosts")"
    # Written in place: /etc/hosts is a bind mount in containers.
    printf '%s %s %s\n%s\n' "$ip" "$1" "$mark" "$rest" | sudo tee "$hosts" >/dev/null
    runzero_cache_alive "$3"
    return
  done
  return 1
}

# runzero_cache_wrap_docker <runner dir> <url>: container jobs and container actions
# get only the variables the runner names on the docker command line, now under the
# dummy name. The wrapper gives them ACTIONS_RESULTS_URL back, set to <url>, or to
# GitHub's own address when <url> is empty.
runzero_cache_wrap_docker() {
  local real
  real="$(command -v docker)" || return 0
  mkdir -p "$1/.runzero-bin"
  {
    printf '#!/bin/bash\nreal=%q\nurl=%q\n' "$real" "$2"
    cat <<'WRAPPER'
args=()
for a in "$@"; do
  case "$a" in
    ACTIONS_RESULTS_ORL) a="ACTIONS_RESULTS_URL=${url:-$ACTIONS_RESULTS_ORL}" ;;
    ACTIONS_RESULTS_ORL=*) a="ACTIONS_RESULTS_URL=${url:-${a#*=}}" ;;
  esac
  args+=("$a")
done
exec "$real" "${args[@]}"
WRAPPER
  } >"$1/.runzero-bin/docker"
  chmod +x "$1/.runzero-bin/docker"
  export PATH="$1/.runzero-bin:$PATH"
}

# runzero_use_actions_cache <runner dir>: must run before config.sh, which records
# PATH for the runner. Leaves a stock runner behind when RUNZERO_ACTIONS_CACHE_URL is
# empty or the server cannot be used.
runzero_use_actions_cache() {
  local dir url hostport host port container_url
  dir="$(cd "$1" && pwd)" || return 1
  # A restarted container keeps the patched worker of its previous start.
  runzero_cache_rename "$dir" ACTIONS_RESULTS_ORL ACTIONS_RESULTS_URL || true
  [ -n "${RUNZERO_ACTIONS_CACHE_URL:-}" ] || return 0
  url="${RUNZERO_ACTIONS_CACHE_URL%/}/" # clients require the trailing slash
  hostport="${url#*://}"
  hostport="${hostport%/}"
  host="${hostport%%:*}"
  port="${hostport#"$host"}"
  port="${port#:}"
  if [ -z "$port" ]; then
    port=80
    [ "${url%%:*}" != https ] || port=443
  fi

  container_url="$url"
  if ! runzero_cache_alive "${url}health"; then
    # A name only this machine's hosts file knows does not resolve in job containers.
    container_url=""
    if ! runzero_cache_map_host "$host" "$port" "${url}health"; then
      echo "⚠️  Actions cache server not reachable at ${url} -- jobs use GitHub's cache"
      return 0
    fi
  fi
  if ! runzero_cache_rename "$dir" ACTIONS_RESULTS_URL ACTIONS_RESULTS_ORL; then
    echo "⚠️  This runner version cannot be pointed at the actions cache server -- jobs use GitHub's cache"
    return 0
  fi
  export ACTIONS_RESULTS_URL="$url"
  runzero_cache_wrap_docker "$dir" "$container_url"
  echo "⚡ Actions cache server connected: ${url}"
}
