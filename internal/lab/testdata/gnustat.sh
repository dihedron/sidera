case $(uname -s) in *BSD)
	stat() {
		command stat -f "$(printf %s "$2" | sed 's/%U/%Su/; s/%G/%Sg/; s/%a/%Mp%Lp/')" "$3" | sed -E 's/(^| )0([0-7]{3})$/\1\2/'
	} ;;
esac
