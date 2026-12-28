check() { test -e "/srv/soak/$1.d/$2"; }
apply() {
	mkdir -p "/srv/soak/$1.d"
	sleep "$3"
	: >"/srv/soak/$1.d/$2"
}
