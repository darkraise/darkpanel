#!/bin/sh
# Darkpanel install script. install.sh is generated from install.sh.in by
# scripts/gen-install-sh, which embeds the trusted release keys; edit the
# template, never install.sh.
#
# Usage:
#   sudo sh install.sh
#       With no arguments, on a terminal, a wizard asks for the role, the
#       version and the addresses or the enrollment token, shows the
#       equivalent command line and installs once confirmed. Prompts read
#       /dev/tty, so curl ... | sudo sh works too.
#   sudo sh install.sh --role controller [--version X.Y.Z] [--base-url URL]
#       [--agent-listen ADDR:PORT]... [--agent-advertise HOST:PORT]
#       [--web-port PORT] [--web-listen http://<ip>:<port>]...
#   sudo sh install.sh --role agent [--version X.Y.Z] [--base-url URL]
#       [--token-file PATH]
#
# With --role agent, PATH holds an enrollment token or a bootstrap bundle from
# darkpanel host create --tailnet-join; the script passes it on unchanged.
#
# The script trusts no transport: it installs a release only when one of the
# embedded keys signed its checksums.txt for exactly that version, so
# --base-url may point at any mirror.
#
# Test hooks:
#   DARKPANEL_INSTALL_SH_LIB=1 defines the functions and runs nothing.
#   DARKPANEL_INSTALL_ROOT=<dir> prefixes every path the script reads or
#   writes under /etc and /usr/local and the socket tables it reads under
#   /proc/net, and only then skips the root check. That
#   is safe because the variable only narrows where the script writes: a
#   caller who is not root can write only what it could write anyway, and sudo
#   does not pass the variable through by default.
# The wizard's prompts read and write the terminal itself, so a script piped
# into sh still asks its questions.
# shellcheck disable=SC2094
set -eu

KEYS='A4259AE92D6E34B3:b3346e2de99a25a4:MCowBQYDK2VwAyEAMzgvlPUVKgfHqaFbRjx9UwVb2scU6ZSJjNCQPIlsSuk='
DEFAULT_BASE_URL='https://github.com/Darkraise/darkpanel/releases/download'

ROOT=${DARKPANEL_INSTALL_ROOT:-}
VERSION_RE='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'

die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

# os_value prints a key's value from os-release, without quotes.
os_value() {
	sed -n "s/^$1=//p" "$ROOT/etc/os-release" | head -n 1 | tr -d '"'
}

check_os() {
	[ -r "$ROOT/etc/os-release" ] || die "cannot read /etc/os-release"
	id=$(os_value ID)
	version_id=$(os_value VERSION_ID)
	case "$id $version_id" in
	"ubuntu 22.04" | "ubuntu 24.04" | "ubuntu 26.04" | "debian 12" | "debian 13") ;;
	*) die "darkpanel supports Ubuntu 22.04, 24.04 and 26.04 and Debian 12 and 13; this host is $(os_value PRETTY_NAME)" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
	x86_64) echo amd64 ;;
	aarch64) echo arm64 ;;
	*) die "darkpanel supports x86_64 and aarch64; this host is $(uname -m)" ;;
	esac
}

# fetch downloads $1 to $2 and fails when the server has no such file.
fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1"
	else
		wget -q -O "$2" "$1"
	fi
}

# newest_stable prints the newest stable version listed in the release index
# $1. There is no JSON parser here: once whitespace is removed, cutting the
# text after every closing brace leaves one line per release object, so a
# release is found by its members whatever their order.
newest_stable() {
	tr -d ' \t\r\n' <"$1" |
		sed 's/}/}\
/g' |
		grep '"channel":"stable"' |
		sed -n 's/.*"version":"\([^"]*\)".*/\1/p' |
		grep -Ev -- '-' |
		sort -t . -k 1,1n -k 2,2n -k 3,3n |
		tail -n 1
}

# hex prints its input as lower-case hexadecimal.
hex() {
	od -An -tx1 -v | tr -d ' \n'
}

# verify_release succeeds when one embedded key signed $1/checksums.txt for
# version $2: a minisign hashed-mode signature (algorithm ED) over the
# BLAKE2b-512 digest of the file, and the global signature over that signature
# and its trusted comment, checked with OpenSSL alone. A missing or bad
# signature file is one failed candidate, not an error.
verify_release() {
	vdir=$1
	vversion=$2
	# Under $tmp the EXIT trap removes it when a signal stops the script.
	if [ -n "${tmp:-}" ]; then
		vtmp="$tmp/verify"
		mkdir "$vtmp" || die "cannot create a temporary directory"
	else
		vtmp=$(mktemp -d) || die "cannot create a temporary directory"
	fi
	verified=1
	openssl dgst -blake2b512 -binary "$vdir/checksums.txt" >"$vtmp/digest"
	for key in $KEYS; do
		kid=${key%%:*}
		rest=${key#*:}
		kle=${rest%%:*}
		kder=${rest#*:}
		sig="$vdir/checksums.txt.$kid.minisig"
		[ -f "$sig" ] || continue
		comment=$(sed -n 3p "$sig")
		case "$comment" in
		"trusted comment: version=$vversion channel=stable purpose=checksums") ;;
		"trusted comment: version=$vversion channel=beta purpose=checksums") ;;
		*) continue ;;
		esac
		sed -n 2p "$sig" | base64 -d >"$vtmp/sig" 2>/dev/null || continue
		[ "$(wc -c <"$vtmp/sig" | tr -d ' ')" = 74 ] || continue
		[ "$(head -c 2 "$vtmp/sig")" = ED ] || continue
		[ "$(head -c 10 "$vtmp/sig" | tail -c 8 | hex)" = "$kle" ] || continue
		tail -c 64 "$vtmp/sig" >"$vtmp/signature"
		printf '%s\n' '-----BEGIN PUBLIC KEY-----' "$kder" '-----END PUBLIC KEY-----' >"$vtmp/key.pem"
		openssl pkeyutl -verify -pubin -inkey "$vtmp/key.pem" -rawin \
			-in "$vtmp/digest" -sigfile "$vtmp/signature" >/dev/null 2>&1 || continue
		sed -n 4p "$sig" | base64 -d >"$vtmp/global" 2>/dev/null || continue
		{
			cat "$vtmp/signature"
			printf '%s' "${comment#trusted comment: }"
		} >"$vtmp/signed"
		openssl pkeyutl -verify -pubin -inkey "$vtmp/key.pem" -rawin \
			-in "$vtmp/signed" -sigfile "$vtmp/global" >/dev/null 2>&1 || continue
		verified=0
		break
	done
	rm -rf "$vtmp"
	return "$verified"
}

# verify_checksum checks the tarball $2 in $1 against its one line of the
# verified checksums.txt.
verify_checksum() {
	awk -v f="$2" '$2 == f || $2 == "*" f' "$1/checksums.txt" >"$1/tarball.sha256"
	[ "$(wc -l <"$1/tarball.sha256" | tr -d ' ')" = 1 ] || die "checksums.txt has no single line for $2"
	(cd "$1" && sha256sum --status -c tarball.sha256) || die "$2 does not match checksums.txt"
}

# install_binary extracts the binary from the tarball $1 into the binary
# directory and points the link at it. The copy is synced before the rename,
# so a crash leaves the old binary or the complete new one. A controller that
# could not start stops it before the rename; /tmp may forbid running programs,
# so the check runs from the binary directory.
install_binary() {
	bindir="$ROOT/usr/local/lib/darkpanel"
	mkdir -p "$tmp/extract"
	tar -xzf "$1" -C "$tmp/extract" darkpanel
	mkdir -p "$bindir"
	chmod 0755 "$bindir"
	cp "$tmp/extract/darkpanel" "$bindir/darkpanel.new-install"
	chmod 0755 "$bindir/darkpanel.new-install"
	sync "$bindir/darkpanel.new-install"
	if [ "$role" = controller ] && ! check_controller "$bindir/darkpanel.new-install"; then
		rm -f "$bindir/darkpanel.new-install"
		rmdir "$bindir" 2>/dev/null || true
		exit 1
	fi
	mv -f "$bindir/darkpanel.new-install" "$bindir/darkpanel"
	sync "$bindir"
	mkdir -p "$ROOT/usr/local/bin"
	ln -sfn "$bindir/darkpanel" "$ROOT/usr/local/bin/darkpanel"
}

# check_controller asks the binary $1 whether the controller could start with
# the chosen options, which it can tell from --web-port on.
check_controller() {
	if ! "$1" system install --help </dev/null 2>/dev/null | grep -q -- --web-port; then
		[ "$web_port" != 8080 ] && ! overridden || return 0
		echo "install.sh: darkpanel $version serves the web UI on port 8080 only, and this server uses port $web_port; choose a newer version" >&2
		return 1
	fi
	set -f
	# shellcheck disable=SC2086 # the arguments hold checked words
	"$1" system install --role controller --check $port_args $listen_args $web_args </dev/null >/dev/null || return 1
	set +f
}

# read_token_file reads the enrollment token or bootstrap bundle from $1,
# refusing a file other users could read or replace. The owner and mode checks
# and the read go through one open descriptor, so a file swapped in after the
# checks is never read. A failed redirection of exec ends the shell with a raw
# error that no || catches, so the path is tested before it is opened.
read_token_file() {
	if ! { [ -f "$1" ] && [ -r "$1" ]; }; then
		die "token file $1 does not exist or cannot be read"
	fi
	exec 3<"$1"
	[ -f /dev/fd/3 ] || die "token file $1 is not a regular file"
	owner=$(stat -L -c %u /dev/fd/3)
	mode=$(stat -L -c %a /dev/fd/3)
	if [ -z "$ROOT" ]; then
		[ "$owner" = 0 ] || die "token file $1 must be owned by root (uid 0), not uid $owner"
	else
		want=$(id -u)
		[ "$owner" = "$want" ] || die "token file $1 must be owned by uid $want, the caller, not uid $owner"
	fi
	case "$mode" in
	600 | 400) ;;
	*) die "token file $1 must have mode 0600 or 0400, not 0$mode" ;;
	esac
	token=$(cat <&3)
	exec 3<&-
	[ -n "$token" ] || die "token file $1 is empty"
}

# need_foreground stops the script when it runs in the background of its
# terminal, where no key typed on it arrives and every prompt would wait
# forever. sudo with use_pty, the default on Debian and Ubuntu, starts a script
# piped into it that way. $1 is appended to the advice.
need_foreground() {
	nf_hint=$1
	nf_stat=$(sed 's/.*) //' "/proc/$$/stat" 2>/dev/null) || return 0
	# shellcheck disable=SC2086 # the fields after the command name hold no spaces
	set -- $nf_stat
	# After the command name: state, ppid, pgrp, session, tty_nr, tpgid.
	[ "$#" -ge 6 ] || return 0
	[ "$6" -le 0 ] || [ "$3" = "$6" ] ||
		die "keys typed on this terminal cannot reach a script piped into sudo; download install.sh and run it as sudo sh install.sh$nf_hint"
}

# read_token prompts for the enrollment token or bootstrap bundle on the
# terminal without echo. /dev/tty exists without a controlling terminal too,
# so only opening it tells whether there is one.
read_token() {
	if ! (: </dev/tty) 2>/dev/null; then
		die "no terminal to read the enrollment token or bootstrap bundle from; pass --token-file"
	fi
	need_foreground ', or pass --token-file'
	trap 'stty echo </dev/tty; exit 130' INT
	trap 'stty echo </dev/tty; exit 143' TERM
	# Echo goes off before the prompt shows, so text typed or pasted at the
	# prompt is never echoed.
	stty -echo </dev/tty
	printf 'Enrollment token or bootstrap bundle: ' >/dev/tty
	IFS= read -r token </dev/tty || token=
	stty echo </dev/tty
	trap 'exit 130' INT
	trap 'exit 143' TERM
	printf '\n' >/dev/tty
	[ -n "$token" ] || die "no enrollment token or bootstrap bundle entered"
}

usage() {
	die "usage: install.sh --role controller|agent [--version X.Y.Z] [--base-url URL] [--token-file PATH] [--agent-listen ADDR:PORT]... [--agent-advertise HOST:PORT] [--web-port PORT] [--web-listen URL]...; with --role agent, the token file holds an enrollment token or bootstrap bundle"
}

# valid_address succeeds for a plain host:port; check_address refuses
# anything else, since addresses are passed on as separate words.
valid_address() {
	case $1 in
	'' | *[!][A-Za-z0-9.:-]*) return 1 ;;
	esac
}

check_address() {
	valid_address "$1" || die "address $1 is not host:port"
}

# check_web refuses a --web-listen value that is not http:// or https://
# followed by an IPv4 address or a bracketed IPv6 address and a port;
# darkpanel system install checks the rest.
check_web() {
	case $1 in *'
'*) die "--web-listen $1 is not http://<ip>:<port> or https://<ip>:<port>" ;; esac
	printf '%s' "$1" | grep -Eq '^https?://([0-9]{1,3}(\.[0-9]{1,3}){3}|\[[0-9A-Fa-f:.]+\]):[0-9]{1,5}$' ||
		die "--web-listen $1 is not http://<ip>:<port> or https://<ip>:<port>"
}

valid_port() {
	case $1 in
	'' | 0* | *[!0-9]* | ??????*) return 1 ;;
	esac
	[ "$1" -ge 1024 ] && [ "$1" -le 65535 ]
}

DROPINS=/etc/systemd/system/darkpanel-controller.service.d

# controller_command prints the command that the drop-ins of the controller's
# unit set, where the last one counts; nothing without a controller.
controller_command() {
	for cc_file in "$ROOT$DROPINS"/*.conf; do
		[ -f "$cc_file" ] || continue
		sed -e ':a' -e '/\\$/{' -e 'N' -e 's/\\\n/ /' -e 'ba' -e '}' "$cc_file"
		echo
	done | sed -n 's/^[[:space:]]*ExecStart[[:space:]]*=[[:space:]]*\([^[:space:]]\)/\1/p' | tail -n 1 | tr -d "\"'"
}

# overridden succeeds when a drop-in made by hand sets the command, so that
# the options of darkpanel system install have no effect.
overridden() {
	ov_file=$(grep -ls '^[[:space:]]*ExecStart[[:space:]]*=[[:space:]]*[^[:space:]]' "$ROOT$DROPINS"/*.conf | tail -n 1)
	[ -n "$ov_file" ] && [ "${ov_file##*/}" != 10-agent.conf ]
}

# current_port prints the port of the web UI on loopback: that of the
# controller on this server, or the default.
current_port() (
	cp_command=$(controller_command)
	set -f
	cp_flag=
	for cp_word in $cp_command; do
		[ "$cp_flag" != --listen ] || cp_word="--listen=$cp_word"
		case $cp_word in
		--listen=loopback) break ;;
		--listen=http://127.* | '--listen=http://[::1]:'*)
			echo "${cp_word##*:}"
			return
			;;
		esac
		cp_flag=$cp_word
	done
	echo 8080
)

# running succeeds when the controller of this server runs, which then holds
# its addresses itself.
running() {
	systemctl -q is-active darkpanel-controller 2>/dev/null
}

# port_used succeeds when a program of this server listens on TCP port $2 of
# the IPv4 address $1, or of every address. For 127.0.0.1 one on ::1 counts
# too, because the web UI needs both. The kernel prints each address as
# hexadecimal words in the byte order of the processor, here little-endian.
port_used() {
	cat "$ROOT/proc/net/tcp" "$ROOT/proc/net/tcp6" 2>/dev/null |
		awk -v ip="$1" -v port="$2" '
			BEGIN {
				split(ip, b, ".")
				v4 = sprintf("%02X%02X%02X%02X", b[4], b[3], b[2], b[1])
				port = sprintf("%04X", port)
				taken["00000000"]
				taken[v4]
				taken["00000000000000000000000000000000"]
				taken["0000000000000000FFFF0000" v4]
				if (ip == "127.0.0.1") taken["00000000000000000000000001000000"]
			}
			$4 == "0A" { split($2, l, ":"); if (l[2] == port && l[1] in taken) used = 1 }
			END { exit !used }'
}

# release_versions prints every well-formed version the release index $1
# lists, in the way newest_stable reads it.
release_versions() {
	tr -d ' \t\r\n' <"$1" |
		sed 's/}/}\
/g' |
		sed -n 's/.*"version":"\([^"]*\)".*/\1/p' |
		grep -E "$VERSION_RE" || true
}

# version_choices prints the versions the wizard offers from the release
# index $1, one "<version> <label>" per line, the default first: the newest
# stable release, then the newest pre-release when it belongs to a newer
# release than that.
version_choices() {
	stable=$(newest_stable "$1")
	pre=$(release_versions "$1" | grep -- '-' | sort -V | tail -n 1)
	[ -z "$stable" ] || echo "$stable stable"
	[ -n "$pre" ] || return 0
	core=${pre%%-*}
	if [ -z "$stable" ] || {
		[ "$core" != "$stable" ] &&
			[ "$(printf '%s\n%s\n' "$stable" "$core" | sort -t . -k 1,1n -k 2,2n -k 3,3n | tail -n 1)" = "$core" ]
	}; then
		echo "$pre pre-release"
	fi
}

IPV4_RE='^[0-9]{1,3}(\.[0-9]{1,3}){3}$'

# address_choices prints the ways agents could reach this controller, one per
# line: "tailscale <ip>" and "route <ip>" when the host has those addresses,
# then "custom" and "later".
address_choices() {
	ts=$(tailscale ip -4 2>/dev/null | head -n 1) || ts=
	route=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.*src \([^ ]*\).*/\1/p' | head -n 1) || route=
	if printf '%s' "$ts" | grep -Eq "$IPV4_RE"; then
		echo "tailscale $ts"
	fi
	if printf '%s' "$route" | grep -Eq "$IPV4_RE"; then
		echo "route $route"
	fi
	echo custom
	echo later
}

TTY=/dev/tty

# ui_init picks whiptail dialogs when the terminal can draw them, else plain
# prompts.
ui_init() {
	if command -v whiptail >/dev/null 2>&1 && [ -n "${TERM:-}" ] && [ "$TERM" != dumb ]; then
		UI=whiptail
	else
		UI=plain
	fi
	TITLE='Darkpanel installer'
}

cancel() {
	printf '\nInstallation cancelled; nothing was changed.\n' >&2
	exit 1
}

# ui_menu asks the question $1 with the default tag $2 and the remaining
# arguments as tag and text pairs, and sets answer to the chosen tag.
ui_menu() {
	u_text=$1
	u_default=$2
	shift 2
	if [ "$UI" = whiptail ]; then
		answer=$(whiptail --title "$TITLE" --notags --default-item "$u_default" --menu "$u_text" 16 76 $(($# / 2)) "$@" 3>&1 1>"$TTY" 2>&3 <"$TTY") || cancel
		return 0
	fi
	printf '\n%s\n' "$u_text" >"$TTY"
	u_n=0
	u_def=1
	u_j=0
	for u_x; do
		u_j=$((u_j + 1))
		if [ $((u_j % 2)) = 1 ]; then
			u_tag=$u_x
		else
			u_n=$((u_n + 1))
			printf '  %s) %s\n' "$u_n" "$u_x" >"$TTY"
			[ "$u_tag" != "$u_default" ] || u_def=$u_n
		fi
	done
	while :; do
		printf 'Choice [%s, q to quit]: ' "$u_def" >"$TTY"
		IFS= read -r u_reply <"$TTY" || cancel
		[ -n "$u_reply" ] || u_reply=$u_def
		case $u_reply in
		q | Q) cancel ;;
		'' | *[!0-9]*) ;;
		*)
			if [ "$u_reply" -ge 1 ] && [ "$u_reply" -le "$u_n" ]; then
				u_j=0
				for u_x; do
					u_j=$((u_j + 1))
					if [ $((u_j % 2)) = 1 ] && [ $(((u_j + 1) / 2)) = "$u_reply" ]; then
						answer=$u_x
						return 0
					fi
				done
			fi
			;;
		esac
		printf 'Enter a number from 1 to %s, or q to quit.\n' "$u_n" >"$TTY"
	done
}

# ui_input asks for the text $1 with the default $2 and sets answer.
ui_input() {
	if [ "$UI" = whiptail ]; then
		answer=$(whiptail --title "$TITLE" --inputbox "$1" 10 76 "$2" 3>&1 1>"$TTY" 2>&3 <"$TTY") || cancel
		return 0
	fi
	if [ -n "$2" ]; then
		printf '%s [%s]: ' "$1" "$2" >"$TTY"
	else
		printf '%s: ' "$1" >"$TTY"
	fi
	IFS= read -r answer <"$TTY" || cancel
	[ -n "$answer" ] || answer=$2
}

# ui_secret asks for the text $1 without echo and sets answer.
ui_secret() {
	if [ "$UI" = whiptail ]; then
		answer=$(whiptail --title "$TITLE" --passwordbox "$1" 10 76 3>&1 1>"$TTY" 2>&3 <"$TTY") || cancel
		return 0
	fi
	trap 'stty echo <"$TTY"; cancel' INT
	stty -echo <"$TTY"
	printf '%s: ' "$1" >"$TTY"
	IFS= read -r answer <"$TTY" || answer=
	stty echo <"$TTY"
	trap cancel INT
	printf '\n' >"$TTY"
}

# ui_error shows why an answer was refused.
ui_error() {
	if [ "$UI" = whiptail ]; then
		whiptail --title "$TITLE" --msgbox "$1" 10 76 <"$TTY" >"$TTY" 2>&1 || true
		return 0
	fi
	printf '%s\n' "$1" >"$TTY"
}

# ui_yesno shows the text $1 and asks the question $2; it succeeds on yes.
ui_yesno() {
	if [ "$UI" = whiptail ]; then
		u_status=0
		whiptail --title "$TITLE" --yesno "$1

$2" 20 76 <"$TTY" >"$TTY" 2>&1 || u_status=$?
		[ "$u_status" != 255 ] || cancel
		return "$u_status"
	fi
	printf '\n%s\n' "$1" >"$TTY"
	while :; do
		printf '%s [Y/n]: ' "$2" >"$TTY"
		IFS= read -r u_reply <"$TTY" || cancel
		case $u_reply in
		'' | y | Y | yes | Yes) return 0 ;;
		n | N | no | No) return 1 ;;
		esac
	done
}

# choose_version sets version from the release index, or as typed when the
# index is out of reach or the operator wants another version.
choose_version() {
	if fetch "$base/index/releases.json" "$tmp/releases.json" 2>/dev/null; then
		version_choices "$tmp/releases.json" >"$tmp/choices"
	else
		ui_error "The list of releases could not be downloaded from $base."
		: >"$tmp/choices"
	fi
	answer=other
	if [ -s "$tmp/choices" ]; then
		set --
		u_first=
		u_note=
		while read -r u_v u_label; do
			[ -n "$u_first" ] || u_first=$u_v
			if [ "$u_label" = stable ]; then
				set -- "$@" "$u_v" "$u_v - stable release"
			else
				set -- "$@" "$u_v" "$u_v - pre-release"
			fi
		done <"$tmp/choices"
		grep -q ' stable$' "$tmp/choices" || u_note='

There is no stable release yet.'
		ui_menu "Which version should be installed?$u_note" "$u_first" "$@" other 'Another version'
	fi
	while [ "$answer" = other ]; do
		ui_input 'Version to install, for example 1.2.0 or 1.3.0-rc.1' ''
		case $answer in *'
'*) ;;
		*) if printf '%s' "$answer" | grep -Eq "$VERSION_RE"; then break; fi ;;
		esac
		ui_error "version $answer is not a semantic version"
		answer=other
	done
	version=$answer
}

# ask_address asks with ui_input until the answer is a host:port, adding
# port 7443 to a bare host when $3 is "port"; an empty answer is allowed when
# there is no default.
ask_address() {
	while :; do
		ui_input "$1" "$2"
		[ -n "$answer" ] || return 0
		if [ "$3" = port ]; then
			case $answer in *:*) ;; *) answer=$answer:7443 ;; esac
		fi
		if valid_address "$answer"; then
			return 0
		fi
		ui_error "address $answer is not host:port"
	done
}

# choose_addresses sets listen_args for the controller.
choose_addresses() {
	address_choices >"$tmp/addresses"
	set --
	u_first=
	while read -r u_kind u_ip; do
		[ -n "$u_first" ] || u_first=$u_kind
		case $u_kind in
		tailscale)
			ts_ip=$u_ip
			set -- "$@" tailscale "Tailscale $u_ip:7443"
			;;
		route)
			route_ip=$u_ip
			set -- "$@" route "This server's address $u_ip:7443 (port 7443 must be open)"
			;;
		custom) set -- "$@" custom 'Another name or address' ;;
		later) set -- "$@" later 'Decide later - each enrollment token names the address' ;;
		esac
	done <"$tmp/addresses"
	ui_menu 'How will agents reach this controller?' "$u_first" "$@"
	advertise=
	listen=
	case $answer in
	tailscale) advertise=$ts_ip:7443 ;;
	route)
		advertise=$route_ip:7443
		listen=$route_ip:7443
		;;
	custom)
		answer=
		while [ -z "$answer" ]; do
			ask_address 'Address agents connect to (host or host:port)' '' port
		done
		advertise=$answer
		ask_address 'Address of this server to listen on (ip:port)' "${route_ip:+$route_ip:7443}" ''
		listen=$answer
		;;
	esac
	listen_args=
	[ -z "$listen" ] || listen_args=" --agent-listen $listen"
	[ -z "$advertise" ] || listen_args="$listen_args --agent-advertise $advertise"
}

# choose_web_port asks for another port for the web UI when another program
# holds the one it would get. A running controller holds its own.
choose_web_port() {
	if overridden || running || ! port_used 127.0.0.1 "$web_port"; then
		return 0
	fi
	u_port=$web_port
	while port_used 127.0.0.1 "$u_port" || [ "$u_port" = 7443 ]; do
		u_port=$((u_port + 1))
	done
	while :; do
		ui_input "Port $web_port of this server is in use by another program. Port for the web UI" "$u_port"
		if ! valid_port "$answer"; then
			ui_error "$answer is not a port from 1024 to 65535"
		elif port_used 127.0.0.1 "$answer" || [ "$answer" = 7443 ]; then
			ui_error "port $answer is taken on this server"
		else
			break
		fi
	done
	web_port=$answer
	port_args=" --web-port $web_port"
}

# valid_web_address succeeds when $1 is <IPv4>:<port> and, where the ip tool
# exists, the IPv4 address is one of this server's.
valid_web_address() {
	u_ip=${1%:*}
	u_port=${1##*:}
	printf '%s' "$u_ip" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' || return 1
	printf '%s' "$u_port" | grep -Eq '^[0-9]{1,5}$' || return 1
	[ "$u_port" -ge 1 ] && [ "$u_port" -le 65535 ] || return 1
	[ "$u_ip" != 0.0.0.0 ] || return 1
	u_rest=$u_ip
	while [ -n "$u_rest" ]; do
		[ "${u_rest%%.*}" -le 255 ] || return 1
		case $u_rest in
		*.*) u_rest=${u_rest#*.} ;;
		*) u_rest= ;;
		esac
	done
	if command -v ip >/dev/null 2>&1; then
		ip -4 -o addr show 2>/dev/null | grep -qF " inet $u_ip/" || return 1
	fi
}

# web_taken succeeds when the web UI cannot have the address <IPv4>:<port> $1:
# the agent listener gets it, or another program holds it. What a running
# controller holds itself is its loopback port and its public address.
web_taken() {
	[ "$1" != "$listen" ] || return 0
	port_used "${1%:*}" "${1##*:}" && ! overridden || return 1
	case $1 in
	"127.0.0.1:$web_port" | "${u_values#http://}") ! running ;;
	esac
}

# choose_web sets web_args, web_url and web_summary for the controller. The
# --listen values of an existing drop-in that the menu cannot express (HTTPS,
# IPv6 or several values) are kept without asking; otherwise the operator
# picks a public plain-HTTP listener or none, with the drop-in's choice as the
# default. The drop-in's loopback listeners, on port $1, are not such values.
choose_web() {
	web_args=
	web_url=
	u_values=
	u_dropin="$ROOT$DROPINS/10-agent.conf"
	set -f
	if [ -f "$u_dropin" ]; then
		u_next=
		for u_w in $(grep '^ExecStart=.' "$u_dropin" | tail -n 1); do
			if [ -n "$u_next" ]; then
				case $u_w in
				loopback | tailscale | "http://127.0.0.1:$1" | "http://[::1]:$1") ;;
				*) u_values="$u_values $u_w" ;;
				esac
			fi
			u_next=
			[ "$u_w" != --listen ] || u_next=1
		done
	fi
	u_values=${u_values# }
	u_count=0
	u_kept=
	for u_w in $u_values; do
		u_count=$((u_count + 1))
		case $u_w in https://* | *'['*) u_kept=1 ;; esac
	done
	[ "$u_count" -le 1 ] || u_kept=1
	if [ -n "$u_kept" ]; then
		for u_w in $u_values; do
			web_args="$web_args --web-listen $u_w"
			[ -n "$web_url" ] || web_url=$u_w
		done
		set +f
		web_summary="Web UI: $u_values (kept from the current install)"
		return 0
	fi
	set +f
	u_open=$web_port
	while [ -n "$route_ip" ] && web_taken "$route_ip:$u_open"; do
		u_open=$((u_open + 1))
	done
	u_custom=${u_values#http://}
	if [ -n "$u_custom" ] && web_taken "$u_custom"; then
		u_custom=${u_custom%:*}:$u_open
	fi
	if [ -n "$route_ip" ] && { [ ! -f "$u_dropin" ] || [ "$u_custom" = "$route_ip:$u_open" ]; }; then
		u_default=route
	elif [ -n "$u_custom" ]; then
		u_default=custom
	else
		u_default=no
	fi
	[ -n "$u_custom" ] || u_custom=${route_ip:+$route_ip:$u_open}
	set --
	[ -z "$route_ip" ] || set -- route "This server's address http://$route_ip:$u_open (port $u_open must be open)"
	ui_menu 'Open the web UI on a public address? It serves plain HTTP: passwords, sessions and the tokens and keys the panel shows cross the network unencrypted.' \
		"$u_default" "$@" \
		custom 'Another address of this server' \
		no 'No - reach it through an SSH tunnel or Tailscale'
	case $answer in
	route) web_url=http://$route_ip:$u_open ;;
	custom)
		while :; do
			ui_input 'Address of this server for the web UI (IPv4, optionally :port)' "$u_custom"
			[ -n "$answer" ] || continue
			case $answer in
			*:*) u_addr=$answer ;;
			*) u_addr=$answer:$web_port ;;
			esac
			if valid_web_address "$u_addr"; then
				if [ "${u_addr##*:}" -lt 1024 ]; then
					ui_error "port ${u_addr##*:} needs root and the panel runs as darkpanel; use port 1024 or higher, such as 8080"
				elif web_taken "$u_addr"; then
					ui_error "port ${u_addr##*:} is taken on this server"
				else
					break
				fi
				continue
			fi
			ui_error "address $answer is not an IPv4 address of this server"
		done
		web_url=http://$u_addr
		;;
	esac
	if [ -n "$web_url" ]; then
		web_args=" --web-listen $web_url"
		web_summary="Web UI: $web_url (plain HTTP, not encrypted)"
	else
		web_summary='Web UI: SSH tunnel or Tailscale only'
	fi
}

# choose_token sets token, or leaves it empty to reinstall with the saved
# agent credentials.
choose_token() {
	if [ -e "$ROOT/etc/darkpanel/agent/current" ] &&
		ui_yesno 'Saved agent credentials were found on this server.' 'Reinstall with them? Answer no to enter a new enrollment token.'; then
		token=
		return 0
	fi
	while :; do
		ui_secret 'Enrollment token or bootstrap bundle'
		token=$answer
		[ -z "$token" ] || return 0
		if [ "$UI" = whiptail ]; then
			ui_error 'Enter the enrollment token or bootstrap bundle, or choose Cancel to quit.'
		else
			ui_error 'Enter the enrollment token or bootstrap bundle, or press Ctrl-C to quit.'
		fi
	done
}

# wizard asks for what the command line would otherwise give.
wizard() {
	ui_init
	trap cancel INT
	ts_ip=
	route_ip=
	ui_menu 'What should this server be?' controller \
		controller 'Controller - runs the panel and manages hosts' \
		agent 'Agent - joins this server to a controller'
	role=$answer
	choose_version
	TITLE="Darkpanel $version installer"
	u_cmd="sudo sh install.sh --role $role --version $version"
	if [ "$role" = controller ]; then
		choose_addresses
		u_kept_port=$web_port
		choose_web_port
		choose_web "$u_kept_port"
		u_cmd="$u_cmd$listen_args$port_args$web_args"
		u_summary="Role: controller
Version: $version
Agents connect to: ${advertise:-the address each enrollment token names}
Agent listener: loopback and Tailscale addresses${listen:+, $listen}
$web_summary${port_args:+
Web UI on this server: http://127.0.0.1:$web_port}"
	else
		choose_token
		if [ -n "$token" ]; then
			u_cmd="$u_cmd --token-file <file holding the token>"
			u_summary="Role: agent
Version: $version
Enrollment: the token you entered"
		else
			u_summary="Role: agent
Version: $version
Enrollment: the saved agent credentials"
		fi
	fi
	ui_yesno "$u_summary

The same install without questions:
  $u_cmd" 'Install now?' || cancel
	trap 'exit 130' INT
	[ "$UI" = plain ] || clear >"$TTY" 2>/dev/null || true
}

# next_steps tells the operator what to do after the wizard installed.
next_steps() {
	if [ "$role" = controller ]; then
		if [ -n "$web_url" ]; then
			u_open="  2. Open the panel at $web_url
     (behind NAT, use this server's public address with the same port)
     or forward the port:"
		else
			u_open='  2. Open the panel from your computer:'
		fi
		cat <<EOF

Next steps:
  1. Create the first admin:
       sudo darkpanel user create --username admin
$u_open
       ssh -L $web_port:127.0.0.1:$web_port <this server>
     then browse to http://127.0.0.1:$web_port${ts_ip:+
     or, over Tailscale, to https://$ts_ip:8443}
  3. Add hosts on the Hosts page.
EOF
	else
		printf '\nThis server now appears on the controller'"'"'s Hosts page.\n'
	fi
}

main() {
	role=''
	version=''
	base_url=''
	token_file=''
	listen_args=''
	web_args=''
	web_url=''
	web_port=''
	port_args=''
	interactive=
	[ $# -gt 0 ] || interactive=1
	while [ $# -gt 0 ]; do
		[ $# -ge 2 ] || usage
		case "$1" in
		--role) role=$2 ;;
		--version) version=$2 ;;
		--base-url) base_url=$2 ;;
		--token-file) token_file=$2 ;;
		--agent-listen)
			check_address "$2"
			listen_args="$listen_args --agent-listen $2"
			;;
		--agent-advertise)
			check_address "$2"
			listen_args="$listen_args --agent-advertise $2"
			;;
		--web-port)
			valid_port "$2" || die "--web-port $2 is not a port from 1024 to 65535"
			web_port=$2
			port_args=" --web-port $2"
			;;
		--web-listen)
			check_web "$2"
			web_args="$web_args --web-listen $2"
			;;
		*) usage ;;
		esac
		shift 2
	done
	if [ -n "$interactive" ]; then
		(: <"$TTY") 2>/dev/null || usage
		need_foreground ''
	else
		case "$role" in
		controller) [ -z "$token_file" ] || die "--token-file is for --role agent" ;;
		agent)
			[ -z "$listen_args" ] || die "--agent-listen and --agent-advertise are for --role controller"
			[ -z "$web_args" ] || die "--web-listen is for --role controller"
			[ -z "$port_args" ] || die "--web-port is for --role controller"
			;;
		*) usage ;;
		esac
	fi
	[ -n "$ROOT" ] || [ "$(id -u)" = 0 ] || die "run as root: sudo sh install.sh ..."
	# Read before anything is downloaded, so a bad token file costs nothing.
	token=''
	[ -z "$token_file" ] || read_token_file "$token_file"
	[ -n "$KEYS" ] || die "this install.sh embeds no trusted release keys and cannot verify a release"
	check_os
	arch=$(detect_arch)
	for tool in openssl sha256sum tar base64 od; do
		command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
	done
	command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || die "curl or wget is required"

	base=${base_url:-$DEFAULT_BASE_URL}
	base=${base%/}
	case "$base" in
	https://* | http://*) ;;
	*) die "--base-url must start with https:// or http://" ;;
	esac

	[ -n "$web_port" ] || web_port=$(current_port)
	tmp=$(mktemp -d) || die "cannot create a temporary directory"
	# A shell killed by a signal skips the EXIT trap; exiting from the
	# signal's own trap runs it.
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	[ -z "$interactive" ] || wizard
	if [ -z "$version" ]; then
		fetch "$base/index/releases.json" "$tmp/releases.json" || die "cannot download $base/index/releases.json"
		version=$(newest_stable "$tmp/releases.json")
		[ -n "$version" ] || die "the release index lists no stable release"
	fi
	case $version in *'
'*) die "version $version is not a semantic version" ;; esac
	printf '%s' "$version" | grep -Eq "$VERSION_RE" || die "version $version is not a semantic version"

	tarball="darkpanel_${version}_linux_${arch}.tar.gz"
	echo "Downloading darkpanel $version for linux/$arch from $base"
	fetch "$base/v$version/$tarball" "$tmp/$tarball" || die "cannot download $tarball"
	fetch "$base/v$version/checksums.txt" "$tmp/checksums.txt" || die "cannot download checksums.txt"
	for key in $KEYS; do
		kid=${key%%:*}
		fetch "$base/v$version/checksums.txt.$kid.minisig" "$tmp/checksums.txt.$kid.minisig" 2>/dev/null ||
			rm -f "$tmp/checksums.txt.$kid.minisig"
	done
	verify_release "$tmp" "$version" || die "no trusted key signed checksums.txt of version $version"
	verify_checksum "$tmp" "$tarball"
	install_binary "$tmp/$tarball"
	echo "Installed darkpanel $version"

	bin="$ROOT/usr/local/lib/darkpanel/darkpanel"
	if [ "$role" = controller ]; then
		if [ -n "$web_args" ] && ! "$bin" system install --help </dev/null 2>/dev/null | grep -q -- --web-listen; then
			echo "darkpanel $version cannot open a public web listener; installing without it" >&2
			web_args=''
			web_url=''
		fi
		set -f
		# shellcheck disable=SC2086 # the arguments hold checked words
		"$bin" system install --role controller $listen_args $port_args $web_args </dev/null
		set +f
	elif [ -n "$token" ]; then
		printf '%s\n' "$token" | "$bin" system install --role agent
	elif [ -e "$ROOT/etc/darkpanel/agent/current" ]; then
		echo "Saved agent credentials found; installing without an enrollment token or bootstrap bundle."
		echo "If this agent was revoked, rerun install.sh with --token-file."
		"$bin" system install --role agent </dev/null
	else
		read_token
		printf '%s\n' "$token" | "$bin" system install --role agent
	fi
	[ -z "$interactive" ] || next_steps
}

if [ "${DARKPANEL_INSTALL_SH_LIB:-}" != 1 ]; then
	main "$@"
fi
