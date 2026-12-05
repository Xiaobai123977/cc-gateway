//go:build unix

package topology

import (
	"os"
	"syscall"
)

func openIndexFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
