# pkg.package: STATE VERSION UPDATE_CACHE NAME... VERSION is for one NAME.
state=$1 version=$2 update=$3
shift 3
pm=$(sr_pkg_manager)
export DEBIAN_FRONTEND=noninteractive ASSUME_ALWAYS_YES=yes
# stem prints that of OpenBSD's names: STEM, STEM--FLAVOUR or STEM%BRANCH
stem() { printf '%s\n' "$1" | sed 's/--.*//; s/%.*//'; }

# installed prints the version of $name that is installed, if any.
installed() {
	# shellcheck disable=SC2016 # the braces are for dpkg-query
	case $pm in
	apt-get) dpkg-query -W -f '${Status} ${Version}\n' "$name" 2>/dev/null | sed -n 's/^[a-z-]* ok installed //p' ;;
	dnf | yum | zypper) rpm -q --qf '%{VERSION}-%{RELEASE}\n' "$name" 2>/dev/null | sed '/ not installed/d' | tail -n 1 ;;
	apk) apk info -e -v "$name" 2>/dev/null | sed -n "s/^$(printf '%s' "$name" | sed 's/[].[*^$/]/\\&/g')-\([0-9]\)/\1/p" ;;
	pacman) pacman -Q "$name" 2>/dev/null | cut -d ' ' -f 2 ;;
	pkg) pkg -N >/dev/null 2>&1 && pkg query %v "$name" 2>/dev/null ;;
	pkg_add) stem=$(stem "$name") && pkg_info -e "$stem-*" 2>/dev/null | sed 's/^inst://' | while read -r p; do
		v=${p#"$stem"-}
		case $name in
		*--*) case "$v-" in *"-${name#*--}-") ;; *) [ "${name#*--}" = "" ] && [ "${v#*-}" = "$v" ] || continue ;; esac ;;
		*%*) case $v in "${name#*%}"*) ;; *) continue ;; esac ;;
		esac
		echo "${v%%-*}"
		break
	done ;;
	pkgin)
		p=$(pkg_info -E "$name" 2>/dev/null) || return 0
		echo "${p##*-}"
		;;
	esac || :
}

# matches HAVE: the version wanted, or a build of it ("1.2" is "1.2-3").
matches() {
	case $1 in
	"$version" | "$version"[-+~]*) return 0 ;;
	esac
	case $pm:$1 in
	pkg:"$version"[_,]* | pkg_add:"$version"p[0-9]* | pkgin:"$version"nb[0-9]*) return 0 ;;
	esac
	return 1
}

# outdated succeeds when the repositories have something newer than $name.
outdated() {
	case $pm in
	apt-get)
		c=$(apt-cache policy "$name" | sed -n 's/^  Candidate: //p')
		[ -n "$c" ] && [ "$c" != "(none)" ] && [ "$c" != "$(installed)" ]
		;;
	dnf | yum)
		code=0
		"$pm" -q check-update "$name" >/dev/null 2>&1 || code=$?
		[ "$code" = 100 ]
		;;
	apk) [ -n "$(apk version -q -l '<' "$name" 2>/dev/null)" ] ;;
	zypper) zypper -n -q list-updates 2>/dev/null | awk -F '|' -v n="$name" '{ gsub(/ /, "", $3) } $3 == n { f = 1 } END { exit !f }' ;;
	pacman) pacman -Qu "$name" >/dev/null 2>&1 ;;
	pkg) [ -n "$(pkg version -q -U -R -n "$name" -l '<' 2>/dev/null)" ] ;;
	pkg_add) pkg_add -I -n -u "$(stem "$name")" 2>&1 | grep -q -e '->' ;;
	pkgin) pkgin -p search "^$name-[0-9]" 2>/dev/null | n="$name" awk -F ';' '{ p = $1; sub(/-[^-]*$/, "", p) } p == ENVIRON["n"] && $2 == "<" { f = 1 } END { exit !f }' ;;
	esac
}

refresh() {
	case $pm in
	apt-get) apt-get -q -o DPkg::Lock::Timeout=120 update ;;
	dnf | yum) "$pm" -q makecache ;;
	apk) apk update -q ;;
	zypper) zypper -n -q refresh ;;
	pacman) pacman -Sy --noconfirm ;;
	pkg) pkg update -q ;;
	pkg_add) ;; # it has no lists
	pkgin) pkgin -y update ;;
	esac
}

# get NAME...: in one transaction, where the package manager has them.
get() {
	case $pm in
	apt-get)
		if [ -n "$version" ]; then
			v=$(apt-cache madison "$1" | awk -F '|' '{ gsub(/ /, "", $2); print $2 }' | while read -r v; do
				if matches "$v"; then
					echo "$v"
					break
				fi
			done)
			[ -n "$v" ] || return 1
			set -- "$1=$v"
		fi
		apt-get -y -q -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=120 --allow-downgrades install -- "$@"
		;;
	dnf | yum)
		if [ -n "$version" ]; then
			"$pm" -y -q install "$1-$version" || return 1
			name=$1
			matches "$(installed)" || "$pm" -y -q downgrade "$1-$version"
			return
		fi
		"$pm" -y -q install "$@" || return 1
		[ "$state" != latest ] || "$pm" -y -q update "$@"
		;;
	apk)
		case $version in
		'') apk add -q -u "$@" ;;
		*-r[0-9]*) apk add -q "$1=$version" ;;
		*) apk add -q "$1~$version" ;;
		esac
		;;
	zypper)
		[ -z "$version" ] || set -- "$1=$version"
		zypper -n -q install --oldpackage -- "$@"
		;;
	pacman) pacman -S --noconfirm "$@" ;;
	pkg) pkg install -y -q "$@" ;;
	pkg_add)
		for name; do
			if [ -n "$(installed)" ]; then
				pkg_add -I -u "$(stem "$name")" || return 1
			else
				pkg_add -I "$name" && [ -n "$(installed)" ] || return 1
			fi
		done
		;;
	pkgin) pkgin -y install "$@" ;;
	esac
}

# install tries once more with fresh lists: those of a new machine are often
# old or missing.
install() {
	if [ "$update" = 1 ]; then
		refresh && get "$@"
	else
		get "$@" || { refresh && get "$@"; }
	fi
}
remove() {
	case $pm in
	apt-get) apt-get -y -q -o DPkg::Lock::Timeout=120 remove -- "$@" ;;
	dnf | yum) "$pm" -y -q remove "$@" ;;
	apk) apk del -q "$@" ;;
	zypper) zypper -n -q remove -- "$@" ;;
	pacman) pacman -R --noconfirm "$@" ;;
	pkg) pkg delete -y -q "$@" ;;
	pkg_add)
		for name; do
			pkg_delete -I "$(stem "$name")" || return 1
		done
		;;
	pkgin) pkg_delete "$@" ;;
	esac
}
# get_pkgin: NetBSD's base system has only pkg_add, which finds no newer versions.
get_pkgin() {
	PKG_PATH="https://cdn.NetBSD.org/pub/pkgsrc/packages/NetBSD/$(uname -p)/$(uname -r)/All" pkg_add pkgin
}

todo='' message=''
# wanted MESSAGE: $name is to change.
wanted() {
	todo="$todo $name"
	message="$message${message:+
}$1"
}
fresh=
for name; do
	have=$(installed)
	case $state in
	absent) [ -z "$have" ] || wanted "$name: $have -> absent" ;;
	present)
		if [ -z "$have" ]; then
			wanted "$name: absent -> ${version:-present}"
		elif [ -n "$version" ] && ! matches "$have"; then
			wanted "$name: $have -> $version"
		fi
		;;
	latest)
		if [ -z "$have" ]; then
			wanted "$name: absent -> latest"
		elif [ "$pm" = pkgin ] && ! sr_have pkgin; then
			wanted "$name: $have -> latest" # only pkgin knows what is newer
		else
			if [ "$update" = 1 ] && [ "$mode" = apply ] && [ -z "$fresh" ]; then
				need_root "refreshing the lists of packages"
				refresh </dev/null >&2 3>&- || sr_fail "cannot refresh the lists of packages"
				fresh=1
			fi
			! outdated || wanted "$name: $have -> latest"
		fi
		;;
	esac
done
if [ -n "$todo" ]; then
	need_root "changing packages"
	if [ -n "$version" ]; then
		case $pm in pacman | pkg | pkg_add | pkgin) sr_fail "$pm installs the version of its repositories only, not $1 $version" precondition ;; esac
	fi
	if [ "$pm" = pkgin ] && [ "$state" != absent ] && ! sr_have pkgin; then
		change "pkgin: absent -> present" get_pkgin
	fi
	what=install
	[ "$state" != absent ] || what=remove
	# shellcheck disable=SC2086 # the names have no spaces
	change "$message" "$what" $todo
fi
versions=
for name; do
	have=$(installed)
	if [ "$mode" = apply ]; then
		if [ "$state" = absent ]; then
			[ -z "$have" ] || sr_fail "$name is still installed"
		elif [ -z "$have" ]; then
			sr_fail "$name is not installed, although $pm reported no error"
		elif [ -n "$version" ] && ! matches "$have"; then
			sr_fail "$name is at $have, not at $version"
		fi
	fi
	versions="$versions$name $have
"
done
sr_emit out versions "$versions"
sr_emit out manager "$pm"
