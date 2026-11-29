package server

import (
	"errors"
	"net"
)

// listenHTTP keeps the accepted listener open and retries only when asking
// the operating system to choose a port. It never changes the bind host.
func listenHTTP(addr string, listen func(string, string) (net.Listener, error)) (net.Listener, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port != "0" {
		return listen("tcp", addr)
	}

	const attempts = 16
	for i := 0; i < attempts; i++ {
		ln, err := listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		if tcp := ln.Addr().(*net.TCPAddr); !browserBlockedPort(tcp.Port) {
			return ln, nil
		}
		if err := ln.Close(); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("could not choose a browser-compatible port; specify --addr with a different port")
}

// browserBlockedPort follows the Fetch Standard's port blocking table:
// https://fetch.spec.whatwg.org/#port-blocking
func browserBlockedPort(port int) bool {
	switch port {
	case 0, 1, 7, 9, 11, 13, 15, 17, 19, 20, 21, 22, 23, 25, 37, 42, 43, 53,
		69, 77, 79, 87, 95, 101, 102, 103, 104, 109, 110, 111, 113, 115, 117, 119,
		123, 135, 137, 139, 143, 161, 179, 389, 427, 465, 512, 513, 514, 515, 526,
		530, 531, 532, 540, 548, 554, 556, 563, 587, 601, 636, 989, 990, 993, 995,
		1719, 1720, 1723, 2049, 3659, 4045, 4190, 5060, 5061, 6000, 6566,
		6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080:
		return true
	}
	return false
}
