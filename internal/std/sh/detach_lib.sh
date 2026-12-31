# What the three scripts of a detached command share: detach, detach_wait and
# detach_end. The directory of the call has:
#   pid      "PID GROUP BOOT START" of the process that waits for the command
#   in       what the command reads
#   out err  what it says, up to a limit
#   rc       its exit code; once this is there, the command is over
#   all      there when out and err are complete
#   late     there when it was ended because its time was up
#   fail     what it gave to sr_fail, and fail.kind

# sr__born PID prints "BOOT START": together with the number, they are one
# process and no other. It fails if there is no such process.
sr__born() {
	if [ -r /proc/sys/kernel/random/boot_id ]; then
		[ -r "/proc/$1/stat" ] || return 1
		# the name, in brackets, may hold anything; START is the 20th word after it
		printf '%s %s\n' "$(cat /proc/sys/kernel/random/boot_id)" "$(sed 's/^.*) //' "/proc/$1/stat" 2>/dev/null | cut -d ' ' -f 20)"
	else
		sr__t=$(ps -o lstart= -p "$1" 2>/dev/null | sed 's/[^A-Za-z0-9:]/_/g')
		[ -n "$sr__t" ] || return 1
		printf '%s %s\n' "$(sysctl -n kern.boottime | sed 's/[^A-Za-z0-9:]/_/g')" "$sr__t"
	fi
}

# sr__group PID prints the group of a process. sshd gives each session a group
# of its own, so it is that of the command and of nothing else.
sr__group() {
	if [ -r "/proc/$1/stat" ] && [ "$(sr_os)" = Linux ]; then
		sed 's/^.*) //' "/proc/$1/stat" | cut -d ' ' -f 3
	else
		ps -o pgid= -p "$1" | sed 's/ //g'
	fi
}

# sr__lives DIR: the process of the call is there still. A zombie is not.
sr__lives() {
	[ -s "$1/pid" ] || return 1
	IFS=' ' read -r sr__pid sr__pgid sr__was <"$1/pid"
	[ "$(sr__born "$sr__pid")" = "$sr__was" ]
}

# sr__stop DIR ends the command with its children: TERM, and KILL if it is
# still there ten seconds later. Not "kill -TERM -- -N", which dash refuses.
sr__stop() {
	sr__lives "$1" || return 0
	kill -s TERM -- "-$sr__pgid" 2>/dev/null || :
	sr__n=0
	while [ "$sr__n" -lt 10 ]; do
		[ ! -e "$1/rc" ] || return 0
		sleep 1
		sr__n=$((sr__n + 1))
	done
	kill -s KILL -- "-$sr__pgid" 2>/dev/null || :
}
