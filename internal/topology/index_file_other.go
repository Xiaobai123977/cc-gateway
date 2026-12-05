//go:build !unix

package topology

import "os"

func openIndexFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
