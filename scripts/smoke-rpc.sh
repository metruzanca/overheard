#!/usr/bin/env bash
# Start the tray daemon on a private session bus and exercise its D-Bus API.
# Usage: smoke-rpc.sh <overheardd> <logfile>
set -euo pipefail

daemon=${1:?usage: smoke-rpc.sh <overheardd> <logfile>}
log=${2:?usage: smoke-rpc.sh <overheardd> <logfile>}

# Keep the run away from the user's real settings, keys and sessions.
tmp=$(mktemp -d)
export XDG_CONFIG_HOME="$tmp/config"
export XDG_DATA_HOME="$tmp/data"
unset OVERHEARD_SUMMARY_API_KEY OVERHEARD_SUMMARY_BASE_URL OVERHEARD_SUMMARY_MODEL

"$daemon" >"$log" 2>&1 &
pid=$!
cleanup() {
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
	rm -rf "$tmp"
}
trap cleanup EXIT

dest=io.github.metruzanca.Overheard.Daemon
path=/io/github/metruzanca/Overheard/Daemon
iface=io.github.metruzanca.Overheard.Daemon

call() {
	gdbus call --session --dest "$dest" --object-path "$path" --method "$iface.$1" "${@:2}"
}

ready=
for _ in $(seq 1 50); do
	if call Status >/dev/null 2>&1; then
		ready=1
		break
	fi
	if ! kill -0 "$pid" 2>/dev/null; then
		echo "daemon exited before answering Status:" >&2
		cat "$log" >&2
		exit 1
	fi
	sleep 0.1
done
if [ -z "$ready" ]; then
	echo "daemon did not answer Status:" >&2
	cat "$log" >&2
	exit 1
fi

expect() {
	# gdbus prints a GVariant string and escapes double quotes when the value
	# contains apostrophes, which the prompt text does.
	normalized=$(printf '%s\n' "$1" | sed 's/\\"/"/g')
	if ! printf '%s\n' "$normalized" | grep -q "$2"; then
		echo "expected $2 in: $(printf '%s' "$1" | cut -c1-200)" >&2
		exit 1
	fi
}

status=$(call Status)
expect "$status" '"recording":false'

config=$(call SummaryConfig)
expect "$config" '"ready":false'
expect "$config" '"apiKey":""'

call SetSummaryConfig "http://127.0.0.1:9/v1" "smoke-model" "smoke-key" >/dev/null
config=$(call SummaryConfig)
expect "$config" '"ready":true'
expect "$config" '"apiKey":"smoke-key"'

call SetSummaryTemplate standup >/dev/null
status=$(call Status)
expect "$status" '"summaryTemplate":"standup"'

if call Summarize /tmp/overheard-smoke-not-a-session general >/dev/null 2>&1; then
	echo "Summarize should reject a path outside the sessions root" >&2
	exit 1
fi

if call RenameSession /tmp/overheard-smoke-not-a-session "Not a session" >/dev/null 2>&1; then
	echo "RenameSession should reject a path outside the sessions root" >&2
	exit 1
fi

call SetSummaryConfig "" "" "" >/dev/null
config=$(call SummaryConfig)
expect "$config" '"ready":false'
expect "$config" '"apiKey":""'

call Quit >/dev/null
for _ in $(seq 1 50); do
	if ! kill -0 "$pid" 2>/dev/null; then
		break
	fi
	sleep 0.1
done
if kill -0 "$pid" 2>/dev/null; then
	echo "daemon did not quit" >&2
	exit 1
fi

echo "RPC smoke test passed"
