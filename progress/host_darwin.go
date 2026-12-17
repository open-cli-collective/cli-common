package progress

import (
	"strings"
	"syscall"
)

func host() (string, string) {
	boot, _ := syscall.Sysctl("kern.bootsessionuuid")
	return strings.TrimSpace(boot), ""
}
