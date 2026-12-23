// Package collect reads the kernel's view of this host: every network
// namespace, its addresses, and its TCP sockets with byte counters, plus
// which process owns each socket. It reports facts only; naming workloads
// and aggregating happen in the registry.
package collect

import "net/netip"

// TCP states from include/net/tcp_states.h.
const (
	StateEstablished = 1
	StateListen      = 10
)

// Snapshot is one sample of the host.
type Snapshot struct {
	Namespaces []Namespace
	// Owners maps a socket inode to the PID holding it open.
	Owners map[uint32]int
}

// Namespace is one network namespace.
type Namespace struct {
	Inode   uint64
	Host    bool // the host's own namespace, PID 1's
	Addrs   []Addr
	Sockets []Socket
}

// Addr is an address assigned to an interface.
type Addr struct {
	Interface string
	IP        netip.Addr
}

// Socket is one TCP socket.
type Socket struct {
	Cookie        uint64
	State         uint8
	Local, Remote netip.AddrPort
	Inode         uint32
	BytesSent     uint64 // acknowledged by the peer
	BytesReceived uint64
}
