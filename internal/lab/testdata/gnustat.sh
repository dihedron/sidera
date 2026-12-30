case $(uname -s) in *BSD)
	stat() {
		format=$(printf %s "$2" | sed 's/%U/%Su/; s/%G/%Sg/; s/%a/%Mp%Lp/')
		shift 2
		command stat -f "$format" "$@" | sed -E 's/(^| )0([0-7]{3})$/\1\2/'
	} ;;
esac
