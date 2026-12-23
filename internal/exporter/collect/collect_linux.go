package collect

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// Sample reads every network namespace found through /proc. procRoot is
// normally /proc; errs receives per-namespace failures, which do not stop
// the sample.
func Sample(procRoot string, errs func(error)) (Snapshot, error) {
	hostIno, err := nsInode(filepath.Join(procRoot, "1/ns/net"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host network namespace: %w", err)
	}
	pids, err := pidDirs(procRoot)
	if err != nil {
		return Snapshot{}, err
	}

	snap := Snapshot{Owners: map[uint32]int{}}
	seen := map[uint64]bool{}
	for _, pid := range pids {
		path := filepath.Join(procRoot, strconv.Itoa(pid), "ns/net")
		ino, err := nsInode(path)
		if err != nil || seen[ino] {
			continue // the process exited, or the namespace is done
		}
		seen[ino] = true
		ns, err := readNamespace(path)
		if err != nil {
			errs(fmt.Errorf("namespace %d of pid %d: %w", ino, pid, err))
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

func readNamespace(path string) (Namespace, error) {
	f, err := os.Open(path)
	if err != nil {
		return Namespace{}, err
	}
	defer f.Close()
	h, err := netlink.NewHandleAt(netns.NsHandle(f.Fd()), unix.NETLINK_ROUTE, unix.NETLINK_INET_DIAG)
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
		ns.Addrs = append(ns.Addrs, Addr{Interface: names[a.LinkIndex], IP: ip.Unmap()})
	}

	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		resp, err := h.SocketDiagTCPInfo(family)
		if err != nil && resp == nil {
			return ns, fmt.Errorf("dump TCP sockets: %w", err)
		}
		for _, r := range resp {
			ns.Sockets = append(ns.Sockets, socket(r))
		}
	}
	return ns, nil
}

func socket(r *netlink.InetDiagTCPInfoResp) Socket {
	m := r.InetDiagMsg
	s := Socket{
		Cookie: uint64(m.ID.Cookie[1])<<32 | uint64(m.ID.Cookie[0]),
		State:  m.State,
		Local:  addrPort(m.ID.Source, m.ID.SourcePort),
		Remote: addrPort(m.ID.Destination, m.ID.DestinationPort),
		Inode:  m.INode,
	}
	if r.TCPInfo != nil {
		s.BytesSent, s.BytesReceived = r.TCPInfo.Bytes_acked, r.TCPInfo.Bytes_received
	}
	return s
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
// usually the parent.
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
		if _, ok := owners[uint32(ino)]; !ok {
			owners[uint32(ino)] = pid
		}
	}
}
