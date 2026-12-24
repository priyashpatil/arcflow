// Package collect reads the kernel's view of this host: every network
// namespace, its addresses, its TCP sockets with byte counters, UDP sockets
// and conntrack flows, and Unix sockets, plus which process owns each
// socket. It reports facts only; naming workloads and aggregating happen in
// the registry.
package collect

import "net/netip"

// States from include/net/tcp_states.h, which UDP and Unix sockets share.
const (
	StateEstablished = 1
	StateClose       = 7 // an unconnected UDP socket
	StateListen      = 10
)

// Collectors selects what Sample reads.
type Collectors struct {
	TCP, UDP, Unix bool
	Conntrack      bool // UDP flows; needs UDP
	// ForwardedTCP adds the TCP flows that are neither from nor to an
	// address of their namespace, such as those a router forwards; needs
	// Conntrack.
	ForwardedTCP bool
	// OwnNamespaceOnly skips every network namespace but the exporter's
	// own, which it reads without entering; entering others needs
	// CAP_SYS_ADMIN.
	OwnNamespaceOnly bool
}

// Collector names for errors and health counters.
const (
	TCP       = "tcp"
	UDP       = "udp"
	Unix      = "unix"
	Conntrack = "conntrack"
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
	Sockets []Socket // TCP
	UDP     []Socket
	Flows   []Flow // conntrack UDP entries
	Unix    []UnixSocket
}

// Flow is one conntrack entry. Orig is the first packet's direction; Reply
// is the answer's, whose source is the real destination after DNAT. Byte
// counts are zero without conntrack accounting.
type Flow struct {
	Proto                      string // TCP or UDP
	OrigSrc, OrigDst, ReplySrc netip.AddrPort
	BytesOrig, BytesReply      uint64
}

// UnixSocket is one Unix socket. Peer is the other end's inode, Name the
// bound path, or @name for an abstract socket; both may be empty.
type UnixSocket struct {
	Inode, Peer uint32
	State       uint8
	Name        string
}

// Addr is an address assigned to an interface. Prefix is the subnet it
// is on, such as 10.10.0.0/20; invalid when unknown.
type Addr struct {
	Interface string
	IP        netip.Addr
	Prefix    netip.Prefix
}

// Socket is one TCP or UDP socket. UDP sockets have no byte counters.
type Socket struct {
	Cookie        uint64
	State         uint8
	Local, Remote netip.AddrPort
	Inode         uint32
	BytesSent     uint64 // acknowledged by the peer
	BytesReceived uint64
}
