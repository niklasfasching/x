package systemd

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func Listen(name, network, addr string) (net.Listener, error) {
	if l, err := Listener(name); l != nil || err != nil {
		return l, err
	}
	return net.Listen(network, addr)
}

func Listener(name string) (net.Listener, error) {
	if pid, err := strconv.Atoi(os.Getenv("LISTEN_PID")); err != nil || pid != os.Getpid() {
		return nil, nil
	}
	n, err := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	if err != nil || n == 0 {
		return nil, nil
	}
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	for i := range n {
		if i >= len(names) || names[i] != name {
			continue
		}
		fd := 3 + i
		syscall.CloseOnExec(fd)
		f := os.NewFile(uintptr(fd), names[i])
		if f == nil {
			return nil, nil
		}
		return net.FileListener(f)
	}
	return nil, nil
}
