package collect

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// Sample reads every network namespace found through /proc. procRoot is
// normally /proc; errs receives per-namespace failures with the collector
// they concern, which do not stop the sample.
func Sample(procRoot string, c Collectors, errs func(collector string, err error)) (Snapshot, error) {
	hostIno, err := nsInode(filepath.Join(procRoot, "1/ns/net"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host network namespace: %w", err)
	}
	ownIno, err := nsInode("/proc/self/ns/net")
	if err != nil {
		return Snapshot{}, fmt.Errorf("read own network namespace: %w", err)
	}
	pids, err := pidDirs(procRoot)
	if err != nil {
		return Snapshot{}, err
	}

	snap := Snapshot{Owners: map[uint32]int{}}
	seen := map[uint64]bool{}
	for _, pid := range pids {
		// The inode comes from the open file, so a reused PID cannot pair
		// one namespace's inode with another's sockets.
		f, err := os.Open(filepath.Join(procRoot, strconv.Itoa(pid), "ns/net"))
		if err != nil {
			continue // the process exited
		}
		var st syscall.Stat_t
		err = syscall.Fstat(int(f.Fd()), &st)
		ino := st.Ino
		if err != nil || seen[ino] || (c.OwnNamespaceOnly && ino != ownIno) {
			f.Close()
			continue // the namespace is done, or it is out of reach
		}
		seen[ino] = true
		ns, err := readNamespace(f, ino == ownIno, c, errs)
		f.Close()
		if err != nil {
			errs(TCP, fmt.Errorf("namespace %d of pid %d: %w", ino, pid, err))
			continue
		}
		ns.Inode, ns.Host = ino, ino == hostIno
		snap.Namespaces = append(snap.Namespaces, ns)
	}
	for _, pid := range pids {
		socketInodes(procRoot, pid, snap.Owners)
	}
	return snap, nil
}

// readNamespace reads the namespace open in f. Its own namespace is read
// without entering it, which needs no capability.
func readNamespace(f *os.File, own bool, c Collectors, errs func(string, error)) (Namespace, error) {
	nsh := netns.None()
	if !own {
		nsh = netns.NsHandle(f.Fd())
	}
	h, err := netlink.NewHandleAt(nsh, unix.NETLINK_ROUTE, unix.NETLINK_INET_DIAG)
	if err != nil {
		return Namespace{}, err
	}
	defer h.Close()

	var ns Namespace
	links, err := h.LinkList()
	if err != nil {
		return ns, fmt.Errorf("list links: %w", err)
	}
	names := map[int]string{}
	for _, l := range links {
		names[l.Attrs().Index] = l.Attrs().Name
	}
	addrs, err := h.AddrList(nil, netlink.FAMILY_ALL)
	if err != nil {
		return ns, fmt.Errorf("list addresses: %w", err)
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok || ip.IsLinkLocalUnicast() {
			continue
		}
		ad := Addr{Interface: names[a.LinkIndex], IP: ip.Unmap()}
		if a.IPNet != nil {
			if ones, bits := a.Mask.Size(); bits == ad.IP.BitLen() {
				ad.Prefix = netip.PrefixFrom(ad.IP, ones).Masked()
			}
		}
		ns.Addrs = append(ns.Addrs, ad)
	}

	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		if !c.TCP {
			break
		}
		resp, err := h.SocketDiagTCPInfo(family)
		if err != nil && resp == nil {
			return ns, fmt.Errorf("dump TCP sockets: %w", err)
		}
		for _, r := range resp {
			s := socket(r.InetDiagMsg)
			if r.TCPInfo != nil {
				s.BytesSent, s.BytesReceived = r.TCPInfo.Bytes_acked, r.TCPInfo.Bytes_received
			}
			ns.Sockets = append(ns.Sockets, s)
		}
	}
	if c.UDP {
		for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
			resp, err := h.SocketDiagUDP(family)
			if err != nil && resp == nil {
				errs(UDP, fmt.Errorf("dump UDP sockets: %w", err))
				break
			}
			for _, r := range resp {
				ns.UDP = append(ns.UDP, socket(r))
			}
		}
	}
	if c.UDP && c.Conntrack {
		flows, err := conntrack(nsh, c.ForwardedTCP, ns.Addrs)
		if err != nil {
			errs(Conntrack, err)
		}
		ns.Flows = flows
	}
	if c.Unix {
		socks, err := unixSockets(nsh)
		if err != nil {
			errs(Unix, err)
		}
		ns.Unix = socks
	}
	return ns, nil
}

// unixSockets dumps the namespace's Unix sockets. netlink v1.3.1's
// UnixSocketDiagInfo reads the family and type bytes swapped, so it stops at
// the first datagram socket, and reads names four bytes too long; the
// request is built here instead.
func unixSockets(nsh netns.NsHandle) ([]UnixSocket, error) {
	s, err := nl.GetNetlinkSocketAt(nsh, netns.None(), unix.NETLINK_INET_DIAG)
	if err != nil {
		return nil, fmt.Errorf("open sock_diag: %w", err)
	}
	defer s.Close()
	req := nl.NewNetlinkRequest(nl.SOCK_DIAG_BY_FAMILY, unix.NLM_F_DUMP)
	req.AddData(unixDiagRequest{})
	req.Sockets = map[int]*nl.SocketHandle{unix.NETLINK_INET_DIAG: {Socket: s}}
	msgs, err := req.Execute(unix.NETLINK_INET_DIAG, nl.SOCK_DIAG_BY_FAMILY)
	if err != nil && !errors.Is(err, nl.ErrDumpInterrupted) {
		return nil, fmt.Errorf("dump Unix sockets: %w", err)
	}
	var socks []UnixSocket
	for _, m := range msgs {
		// struct unix_diag_msg: family, type, state, pad, inode, cookie[2].
		if len(m) < 16 || m[0] != unix.AF_UNIX {
			continue
		}
		u := UnixSocket{State: m[2], Inode: binary.NativeEndian.Uint32(m[4:8])}
		attrs, err := nl.ParseRouteAttr(m[16:])
		if err != nil {
			continue
		}
		for _, a := range attrs {
			switch a.Attr.Type {
			case netlink.UNIX_DIAG_NAME:
				u.Name = unixName(a.Value)
			case netlink.UNIX_DIAG_PEER:
				if len(a.Value) >= 4 {
					u.Peer = binary.NativeEndian.Uint32(a.Value)
				}
			}
		}
		socks = append(socks, u)
	}
	return socks, nil
}

// unixDiagRequest is struct unix_diag_req asking for every state with names
// and peers.
type unixDiagRequest struct{}

func (unixDiagRequest) Len() int { return 24 }

func (unixDiagRequest) Serialize() []byte {
	b := make([]byte, 24)
	b[0] = unix.AF_UNIX
	binary.NativeEndian.PutUint32(b[4:], ^uint32(0)) // states
	binary.NativeEndian.PutUint32(b[12:], 1<<netlink.UNIX_DIAG_NAME|1<<netlink.UNIX_DIAG_PEER)
	return b
}

// conntrack lists the namespace's UDP flows, and with fwdTCP the TCP flows
// neither from nor to one of its addresses, on a handle of its own so a
// kernel without conntrack costs only this collector.
func conntrack(nsh netns.NsHandle, fwdTCP bool, addrs []Addr) ([]Flow, error) {
	h, err := netlink.NewHandleAt(nsh, unix.NETLINK_NETFILTER)
	if err != nil {
		return nil, fmt.Errorf("open conntrack: %w", err)
	}
	defer h.Close()
	var flows []Flow
	for _, family := range []netlink.InetFamily{unix.AF_INET, unix.AF_INET6} {
		resp, err := h.ConntrackTableList(netlink.ConntrackTable, family)
		if err != nil && resp == nil {
			return flows, fmt.Errorf("dump conntrack: %w", err)
		}
		for _, f := range resp {
			proto := UDP
			if f.Forward.Protocol == unix.IPPROTO_TCP && fwdTCP {
				proto = TCP
			} else if f.Forward.Protocol != unix.IPPROTO_UDP {
				continue
			}
			fl := Flow{
				Proto:      proto,
				OrigSrc:    addrPort(f.Forward.SrcIP, f.Forward.SrcPort),
				OrigDst:    addrPort(f.Forward.DstIP, f.Forward.DstPort),
				ReplySrc:   addrPort(f.Reverse.SrcIP, f.Reverse.SrcPort),
				BytesOrig:  f.Forward.Bytes,
				BytesReply: f.Reverse.Bytes,
			}
			// The sockets report a TCP flow to or from this namespace.
			if proto == TCP && slices.ContainsFunc(addrs, func(a Addr) bool {
				return a.IP == fl.OrigSrc.Addr() || a.IP == fl.ReplySrc.Addr()
			}) {
				continue
			}
			flows = append(flows, fl)
		}
	}
	return flows, nil
}

func socket(m *netlink.Socket) Socket {
	return Socket{
		Cookie: uint64(m.ID.Cookie[1])<<32 | uint64(m.ID.Cookie[0]),
		State:  m.State,
		Local:  addrPort(m.ID.Source, m.ID.SourcePort),
		Remote: addrPort(m.ID.Destination, m.ID.DestinationPort),
		Inode:  m.INode,
	}
}

// unixName turns UNIX_DIAG_NAME into a path, which ends at its NUL, or an
// abstract name, whose NULs read as @, as ss shows them.
func unixName(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] != 0 {
		name, _, _ := strings.Cut(string(raw), "\x00")
		return name
	}
	return strings.ReplaceAll(string(raw), "\x00", "@")
}

func addrPort(ip []byte, port uint16) netip.AddrPort {
	a, _ := netip.AddrFromSlice(ip)
	return netip.AddrPortFrom(a.Unmap(), port)
}

func nsInode(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return st.Ino, nil
}

func pidDirs(procRoot string) ([]int, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids, nil
}

// socketInodes records the socket inodes pid holds open. Pids arrive in
// ascending order, so a socket shared after fork goes to its lowest PID,
// usually the parent; but not to PID 1 when another process holds it too,
// as the service a systemd socket unit starts does.
func socketInodes(procRoot string, pid int, owners map[uint32]int) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, fd := range fds {
		link, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if err != nil || !strings.HasPrefix(link, "socket:[") {
			continue
		}
		ino, err := strconv.ParseUint(strings.TrimSuffix(link[len("socket:["):], "]"), 10, 32)
		if err != nil {
			continue
		}
		if o, ok := owners[uint32(ino)]; !ok || o == 1 {
			owners[uint32(ino)] = pid
		}
	}
}
