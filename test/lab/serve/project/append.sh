# append.sh NAME STEP SECONDS: one line for the step, with the address of the
# worker that did it. SSH_CONNECTION is of the session that runs this.
mkdir -p /srv/soak
sleep "$3"
from=${SSH_CONNECTION:-unknown}
echo "$2 ${from%% *} $(date +%s)" >>"/srv/soak/$1"
