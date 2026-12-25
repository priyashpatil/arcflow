// Package contract defines the arcflow-exporter metric contract shared by
// the exporter, the lab simulator, and the server. See
// docs/spec/metrics-contract.md; any change here is a contract change.
package contract

// Version is the contract version published in arcflow_exporter_info.
const Version = "v1alpha1"

// Metric names.
const (
	ExporterInfo          = "arcflow_exporter_info"
	ExporterSeries        = "arcflow_exporter_series"
	ExporterCollectErrors = "arcflow_exporter_collect_errors_total"
	ExporterTruncated     = "arcflow_exporter_truncated_total"
	ExporterFiltered      = "arcflow_exporter_filtered_total"
	ExporterLastSample    = "arcflow_exporter_last_sample_timestamp_seconds"

	HostAddress     = "arcflow_host_address"
	WorkloadInfo    = "arcflow_workload_info"
	WorkloadTrigger = "arcflow_workload_trigger"
	WorkloadRunning = "arcflow_workload_running"

	Listener        = "arcflow_listener"
	Connections     = "arcflow_connections"
	ConnectionBytes = "arcflow_connection_bytes_total"
	PortMapping     = "arcflow_port_mapping"

	UnixListener    = "arcflow_unix_listener"
	UnixConnections = "arcflow_unix_connections"

	PeerName = "arcflow_peer_name"
)

// Label names.
const (
	LabelHost          = "host"
	LabelNetwork       = "network"
	LabelContract      = "contract"
	LabelVersion       = "version"
	LabelMode          = "mode"
	LabelCollector     = "collector"
	LabelInterface     = "interface"
	LabelAddress       = "address"
	LabelScope         = "scope"
	LabelPrefix        = "prefix"
	LabelWorkload      = "workload"
	LabelKind          = "kind"
	LabelGroup         = "group"
	LabelRole          = "role"
	LabelName          = "name"
	LabelImage         = "image"
	LabelProto         = "proto"
	LabelPort          = "port"
	LabelNetns         = "netns"
	LabelDirection     = "direction"
	LabelPeer          = "peer"
	LabelPeerHost      = "peer_host"
	LabelPeerDomain    = "peer_domain"
	LabelFlow          = "flow"
	LabelHostAddress   = "host_address"
	LabelHostPort      = "host_port"
	LabelContainerPort = "container_port"
	LabelPath          = "path"
)

// Label values.
const (
	ModeStandard = "standard"
	ModeEBPF     = "ebpf"

	ScopeHost    = "host"
	ScopeNetwork = "network"

	NetnsHost    = "host"
	NetnsPrivate = "private"

	DirectionInbound  = "inbound"
	DirectionOutbound = "outbound"
	// DirectionForwarded is a flow the host routes between two others: its
	// workload is the client group that sent it, its peer the destination.
	DirectionForwarded = "forwarded"

	FlowSent     = "sent"
	FlowReceived = "received"

	ProtoTCP = "tcp"
	ProtoUDP = "udp"

	// PeerPublic stands for every address outside private ranges, unless
	// the exporter keeps outbound ones as addresses or /24 and /48 networks.
	PeerPublic = "public"
	// PeerClients prefixes a client group, inbound clients an exporter's
	// fold rule publishes under one name, such as clients/vpn-clients.
	PeerClients = "clients/"

	KindCompose   = "compose"
	KindK8s       = "k8s"
	KindContainer = "container"
	KindSystemd   = "systemd"
	KindProcess   = "process"

	// TriggerTimer is a systemd timer that starts a workload on a schedule.
	TriggerTimer = "timer"
)
