package mesh

import (
	"net/netip"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

// What a host's kernel can do, as HostCheck.Kernel says it.
const (
	KernelYes       = "yes"
	KernelContainer = "container" // the host is a container, and the machine it runs on has not loaded WireGuard
	KernelNo        = "no"
)

// Whether a host runs Docker.
const (
	DockerAbsent  = "absent"
	DockerPresent = "present"
	DockerSilent  = "silent" // it is there and does not answer
)

// The states of a network's interface on a host.
const (
	InterfaceUp        = "up"
	InterfaceMissing   = "missing"
	InterfaceDifferent = "different" // it is not as the host's own record has it
)

// Whether a host's firewall lets the others in to its UDP port.
const (
	PortYes     = "yes"
	PortNo      = "no"
	PortUnknown = "unknown"
)

// How a host holds a firewall rule of a network.
const (
	RuleHeld    = "held"
	RuleOther   = "other"   // another rule of the host has the same content
	RulePart    = "part"    // it is there for IPv4 or for IPv6 alone
	RuleChanged = "changed" // it is there with another content, such as the port of before
	RuleMissing = "missing"
)

// NoInput is the input of a read that takes none.
type NoInput struct{}

// NetworkCreateInput is the input of wireguard.network.create.
type NetworkCreateInput struct {
	core.Guarded
	Name        string       `json:"name" jsonschema_description:"Up to 12 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen; unique. Each host names its interface after it: wg-office."`
	Range       string       `json:"range,omitempty" jsonschema_description:"A private IPv4 network from /22 to /27 that no host and no other network uses, such as 10.83.7.0/24. The lower half is for hosts, the upper one for devices. Left out, Darkpanel picks a free /24."`
	Port        int          `json:"port,omitempty" jsonschema:"minimum=1024,maximum=65535" jsonschema_description:"The UDP port the hosts listen on. A host where it is taken gets the next free one. Left out, the lowest from 51820 that no other network uses."`
	HostsOpen   *bool        `json:"hostsOpen,omitempty" jsonschema_description:"Whether the hosts may reach every port of each other; true when left out. With false only ports that are open to everyone, and the published ports of containers as the firewall's Docker integration has it."`
	DevicesOpen *bool        `json:"devicesOpen,omitempty" jsonschema_description:"Whether a device may reach every port of its hosts; false when left out."`
	MTU         int          `json:"mtu,omitempty" jsonschema:"minimum=1280,maximum=1420" jsonschema_description:"The largest packet inside the tunnels. Left out, 80 less than the smallest MTU of the interfaces the hosts reach each other through."`
	Hosts       []HostChoice `json:"hosts" jsonschema:"minItems=1,maxItems=64" jsonschema_description:"The hosts to connect. Each has to be online."`
}

// HostChoice is a host of a new network.
type HostChoice struct {
	HostID   string `json:"hostId" jsonschema:"minLength=1"`
	Endpoint string `json:"endpoint,omitempty" jsonschema_description:"Where the other hosts reach it, as wireguard.host.add takes it."`
}

// NetworkUpdateInput is the input of wireguard.network.update. What is left
// out stays as it is.
type NetworkUpdateInput struct {
	core.Guarded
	Network     string `json:"network" jsonschema_description:"The network's name."`
	HostsOpen   *bool  `json:"hostsOpen,omitempty" jsonschema_description:"Whether the hosts may reach every port of each other."`
	DevicesOpen *bool  `json:"devicesOpen,omitempty" jsonschema_description:"Whether a device may reach every port of its hosts."`
	MTU         int    `json:"mtu,omitempty" jsonschema:"minimum=1280,maximum=1420" jsonschema_description:"The largest packet inside the tunnels."`
}

// NetworkDeleteInput is the input of wireguard.network.delete.
type NetworkDeleteInput struct {
	core.Guarded
	Network string `json:"network" jsonschema_description:"The network's name."`
}

// HostAddInput is the input of wireguard.host.add.
type HostAddInput struct {
	core.Guarded
	Network  string `json:"network" jsonschema_description:"The network's name."`
	HostID   string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"A host that is online and not in the network."`
	Endpoint string `json:"endpoint,omitempty" jsonschema_description:"Where the other hosts reach it: a public or private IP address, with or without a port, such as 203.0.113.7:51820 or [2001:db8::7]:51820, or none for a host that only connects to others. Left out, the first one that wireguard.host.list proposes."`
}

// HostUpdateInput is the input of wireguard.host.update.
type HostUpdateInput struct {
	Network  string `json:"network" jsonschema_description:"The network's name."`
	HostID   string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"A host of the network."`
	Endpoint string `json:"endpoint" jsonschema:"minLength=1" jsonschema_description:"Where the other hosts reach it from now on, as wireguard.host.add takes it."`
}

// HostRemoveInput is the input of wireguard.host.remove.
type HostRemoveInput struct {
	core.Guarded
	Network string `json:"network" jsonschema_description:"The network's name."`
	HostID  string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"A host of the network."`
}

// HostSyncInput is the input of wireguard.host.sync.
type HostSyncInput struct {
	Network string `json:"network" jsonschema_description:"The network's name."`
	HostID  string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"A host of the network."`
}

// HostClearInput is the input of wireguard.host.clear. The network is given by
// its id, because this controller may not know it.
type HostClearInput struct {
	Network string `json:"network" jsonschema:"pattern=^[0-9A-HJKMNP-TV-Z]{26}$" jsonschema_description:"The id of the network, as wireguard.host.get shows it."`
	HostID  string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"The host that still has it."`
}

// DeviceAddInput is the input of wireguard.device.add.
type DeviceAddInput struct {
	Network   string   `json:"network" jsonschema_description:"The network's name."`
	Name      string   `json:"name" jsonschema_description:"Up to 31 lower-case letters, digits and hyphens, starting with a letter or digit; unique in the network."`
	Hosts     []string `json:"hosts" jsonschema:"minItems=1,maxItems=8,uniqueItems=true" jsonschema_description:"The ids of the hosts it reaches. Each needs an address the device can reach."`
	PublicKey string   `json:"publicKey,omitempty" jsonschema_description:"The public key of a pair the device made itself, 44 characters. Left out, Darkpanel makes the pair and shows the private key once, in the configuration."`
}

// DeviceRemoveInput is the input of wireguard.device.remove.
type DeviceRemoveInput struct {
	core.Guarded
	Network string `json:"network" jsonschema_description:"The network's name."`
	Name    string `json:"name" jsonschema_description:"The device's name."`
}

// DeviceAdded is the output of wireguard.device.add.
type DeviceAdded struct {
	Name    string       `json:"name"`
	Address string       `json:"address" jsonschema_description:"Its address in the network."`
	Hosts   []DeviceHost `json:"hosts"`
	Config  string       `json:"config" secret:"true" jsonschema_description:"The configuration for the device's WireGuard app. It is shown once: Darkpanel does not keep the private key in it."`
}

// DeviceHost is a host as the configuration of a device names it.
type DeviceHost struct {
	Host      string `json:"host" jsonschema_description:"Its name."`
	PublicKey string `json:"publicKey"`
	Endpoint  string `json:"endpoint" jsonschema_description:"Where the device reaches it."`
}

// NetworkList is the output of wireguard.network.list.
type NetworkList struct {
	Networks []Network  `json:"networks"`
	Removals []Removal  `json:"removals" jsonschema_description:"What hosts still have to take down of networks they are no longer in."`
	AsOf     *time.Time `json:"asOf" jsonschema:"nullable" jsonschema_description:"When a host last answered; null before the first time."`
}

// Network is a network with its state.
type Network struct {
	Name        string    `json:"name"`
	Range       string    `json:"range"`
	Port        int       `json:"port" jsonschema_description:"The UDP port of the hosts, but for those where it was taken."`
	MTU         int       `json:"mtu"`
	HostsOpen   bool      `json:"hostsOpen" jsonschema_description:"Whether the hosts may reach every port of each other."`
	DevicesOpen bool      `json:"devicesOpen" jsonschema_description:"Whether a device may reach every port of its hosts."`
	Hosts       int       `json:"hosts" jsonschema_description:"How many hosts it has."`
	Devices     int       `json:"devices" jsonschema_description:"How many devices it has."`
	Connected   int       `json:"connected" jsonschema_description:"How many pairs of hosts are connected."`
	Pairs       int       `json:"pairs" jsonschema_description:"How many pairs of hosts there are, without those that cannot reach each other."`
	State       string    `json:"state" jsonschema:"enum=attention,enum=working,enum=waiting,enum=ok" jsonschema_description:"attention: something needs a step; working: a host is being set up; waiting: a host is not there."`
	StateDetail string    `json:"stateDetail" jsonschema_description:"What the state is about, in words; empty when there is nothing to add."`
	CreatedAt   time.Time `json:"createdAt"`
}

// Removal is a network that a host still has to take down.
type Removal struct {
	Network string     `json:"network" jsonschema_description:"The network's id."`
	Name    string     `json:"name" jsonschema_description:"The network's name."`
	HostID  string     `json:"hostId"`
	Host    string     `json:"host" jsonschema_description:"The host's name."`
	State   string     `json:"state" jsonschema:"enum=working,enum=offline,enum=silent,enum=old,enum=off,enum=refused,enum=revoked" jsonschema_description:"working: the host is about to be told; the others as for a host of a network."`
	Detail  string     `json:"detail" jsonschema_description:"The state in words."`
	RetryAt *time.Time `json:"retryAt" jsonschema:"nullable" jsonschema_description:"When it is tried again after the host refused; null otherwise."`
}

// NetworkGetInput is the input of wireguard.network.get.
type NetworkGetInput struct {
	Network string `json:"network" jsonschema_description:"The network's name."`
}

// NetworkDetails is the output of wireguard.network.get.
type NetworkDetails struct {
	Network Network    `json:"network"`
	Members []Member   `json:"members" jsonschema_description:"Its hosts, by name."`
	Devices []Device   `json:"devices" jsonschema_description:"By name, with those that a host still lets in after they were removed."`
	AsOf    *time.Time `json:"asOf" jsonschema:"nullable" jsonschema_description:"When a host last answered; null before the first time."`
}

// Member is a host of a network.
type Member struct {
	HostID          string       `json:"hostId"`
	Host            string       `json:"host" jsonschema_description:"Its name."`
	Address         string       `json:"address" jsonschema_description:"Its address in the network."`
	Port            int          `json:"port" jsonschema_description:"The UDP port it listens on."`
	Endpoint        string       `json:"endpoint" jsonschema_description:"Where the others reach it; empty for a host that only connects to them."`
	EndpointKind    string       `json:"endpointKind" jsonschema:"enum=,enum=own,enum=private,enum=seen" jsonschema_description:"own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on."`
	PublicKey       string       `json:"publicKey" jsonschema_description:"Empty until the host has made its key."`
	State           string       `json:"state" jsonschema:"enum=revoked,enum=offline,enum=silent,enum=old,enum=off,enum=key,enum=refused,enum=firewall,enum=working,enum=current" jsonschema_description:"offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up."`
	Since           *time.Time   `json:"since" jsonschema:"nullable" jsonschema_description:"Since when it has been offline or silent; null in every other state."`
	Detail          string       `json:"detail" jsonschema_description:"The state in words, with what the host said."`
	RetryAt         *time.Time   `json:"retryAt" jsonschema:"nullable" jsonschema_description:"When it is told again after it refused, or after something on it undid the last change; null otherwise."`
	Firewall        string       `json:"firewall" jsonschema:"enum=,enum=on,enum=off,enum=unmanaged" jsonschema_description:"What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered."`
	PortState       string       `json:"portState" jsonschema:"enum=open,enum=other,enum=closed,enum=unknown,enum=off,enum=unmanaged,enum=none" jsonschema_description:"Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to."`
	PortRule        string       `json:"portRule" jsonschema:"enum=placed,enum=other,enum=deleted,enum=refused,enum=none" jsonschema_description:"The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule."`
	HostsRule       string       `json:"hostsRule" jsonschema:"enum=placed,enum=other,enum=deleted,enum=refused,enum=none" jsonschema_description:"The rule that lets the other hosts in to every port."`
	DevicesRule     string       `json:"devicesRule" jsonschema:"enum=placed,enum=other,enum=deleted,enum=refused,enum=none" jsonschema_description:"The rule that lets its devices in to every port."`
	Docker          string       `json:"docker" jsonschema:"enum=,enum=absent,enum=present,enum=silent" jsonschema_description:"Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered."`
	ControllerPath  bool         `json:"controllerPath" jsonschema_description:"Whether its agent reaches the controller through this network."`
	SuggestEndpoint string       `json:"suggestEndpoint" jsonschema_description:"Where the others reach it instead of at its address; empty without such a place."`
	SuggestMTU      int          `json:"suggestMtu" jsonschema_description:"The MTU the network would need for this host; 0 when the one it has will do."`
	ReadAt          *time.Time   `json:"readAt" jsonschema:"nullable" jsonschema_description:"When it last answered; null before the first time."`
	Peers           []Connection `json:"peers" jsonschema_description:"Its connections, to the hosts first."`
}

// Connection is the connection of a host to another host or to a device, as
// the host sees it.
type Connection struct {
	Host        string     `json:"host" jsonschema_description:"The name of the other host; empty for a device."`
	Device      string     `json:"device" jsonschema_description:"The name of the device; empty for a host."`
	State       string     `json:"state" jsonschema_description:"For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never."`
	Why         string     `json:"why" jsonschema_description:"Why it is not connected, in words."`
	Hint        string     `json:"hint" jsonschema_description:"What to do about it, or what may be the cause."`
	Endpoint    string     `json:"endpoint" jsonschema_description:"Where the host reaches the other end now; empty when it does not know."`
	HandshakeAt *time.Time `json:"handshakeAt" jsonschema:"nullable" jsonschema_description:"When the last session began; null without one."`
	RX          uint64     `json:"rx" jsonschema_description:"The bytes received since the interface was made."`
	TX          uint64     `json:"tx" jsonschema_description:"The bytes sent since the interface was made."`
}

// Device is a phone or another machine without an agent.
type Device struct {
	Name      string         `json:"name"`
	Address   string         `json:"address" jsonschema_description:"Its address in the network."`
	PublicKey string         `json:"publicKey"`
	State     string         `json:"state" jsonschema:"enum=removed,enum=connected,enum=old-key,enum=old-address,enum=blocked,enum=seen,enum=never" jsonschema_description:"removed: a host still lets it in; old-key and old-address: its configuration names an old key or address of a host; blocked: it cannot reach a host now; seen: it was connected before."`
	Detail    string         `json:"detail" jsonschema_description:"The state in words."`
	SeenAt    *time.Time     `json:"seenAt" jsonschema:"nullable" jsonschema_description:"When its last session with a host began; null without one."`
	CreatedAt time.Time      `json:"createdAt"`
	Hosts     []DeviceMember `json:"hosts" jsonschema_description:"The hosts it is attached to, by name."`
}

// DeviceMember is what is known of a device at one of its hosts.
type DeviceMember struct {
	HostID string     `json:"hostId"`
	Host   string     `json:"host" jsonschema_description:"The host's name."`
	State  string     `json:"state" jsonschema:"enum=removed,enum=connected,enum=old-key,enum=old-address,enum=blocked,enum=seen,enum=never"`
	Why    string     `json:"why" jsonschema_description:"The state in words."`
	Hint   string     `json:"hint" jsonschema_description:"What to do about it, or what may be the cause."`
	SeenAt *time.Time `json:"seenAt" jsonschema:"nullable" jsonschema_description:"When its last session with this host began; null without one."`
	RX     uint64     `json:"rx" jsonschema_description:"The bytes the host received from it."`
	TX     uint64     `json:"tx" jsonschema_description:"The bytes the host sent to it."`
}

// HostListInput is the input of wireguard.host.list.
type HostListInput struct {
	Network string `json:"network,omitempty" jsonschema_description:"The name of a network to add a host to: each host then says whether the network fits there."`
}

// HostList is the output of wireguard.host.list.
type HostList struct {
	Hosts []HostOption `json:"hosts" jsonschema_description:"The enrolled hosts, by name."`
}

// HostOption is a host that could join a network, or why it cannot.
type HostOption struct {
	HostID    string     `json:"hostId"`
	Name      string     `json:"name"`
	State     string     `json:"state" jsonschema:"enum=ready,enum=member,enum=offline,enum=silent,enum=old,enum=off,enum=container,enum=unsupported,enum=refused" jsonschema_description:"member: it is in the network; silent: it did not answer in time; old: its agent does not know this module; off: the module is turned off there; container: the machine it runs on has not loaded WireGuard; unsupported: its kernel has none; refused: the network's range or name does not fit there."`
	Reason    string     `json:"reason" jsonschema_description:"Why it cannot be added, in words; empty when it can."`
	Endpoints []Endpoint `json:"endpoints" jsonschema_description:"Where the other hosts may reach it, the best first."`
}

// Endpoint is a place where a host may be reached.
type Endpoint struct {
	Value string `json:"value" jsonschema_description:"An IP address, without a port."`
	Kind  string `json:"kind" jsonschema:"enum=own,enum=private,enum=seen" jsonschema_description:"own: on an interface of the host; private: in a private network it shares with another host; seen: of the router or provider in front of it, which has to pass the port on."`
}

// HostGetInput is the input of wireguard.host.get.
type HostGetInput struct {
	HostID string `json:"hostId" jsonschema:"minLength=1"`
}

// HostDetails is the output of wireguard.host.get.
type HostDetails struct {
	Networks  []HostNetwork    `json:"networks" jsonschema_description:"The networks it is in."`
	Removals  []Removal        `json:"removals" jsonschema_description:"What it still has to take down."`
	Others    []UnknownNetwork `json:"others" jsonschema_description:"Networks it holds that are no part of this fleet, such as those of another controller."`
	Unmanaged []Unmanaged      `json:"unmanaged" jsonschema_description:"WireGuard interfaces made outside Darkpanel, which it leaves alone."`
	Unread    string           `json:"unread" jsonschema_description:"Why the host did not answer, so that others and unmanaged say nothing; empty when it did."`
}

// HostNetwork is a network of a host, with the host's part in it.
type HostNetwork struct {
	Network string `json:"network" jsonschema_description:"The network's id."`
	Name    string `json:"name" jsonschema_description:"The network's name."`
	Range   string `json:"range"`
	Member
}

// UnknownNetwork is a network that a host holds and this controller does not
// know.
type UnknownNetwork struct {
	Network string `json:"network" jsonschema_description:"The network's id."`
	Name    string `json:"name" jsonschema_description:"The network's name."`
	Range   string `json:"range"`
	Foreign bool   `json:"foreign" jsonschema_description:"Whether it was set up for another host, of which this one is a copy."`
}

// Unmanaged is a WireGuard interface made outside Darkpanel.
type Unmanaged struct {
	Interface string `json:"interface"`
	Port      uint16 `json:"port" jsonschema_description:"Its UDP port."`
	Peers     int    `json:"peers" jsonschema_description:"How many peers it has."`
}

// InterfaceApplyInput is the input of wireguard.interface.apply: a network as
// the host shall hold it.
type InterfaceApplyInput struct {
	core.Guarded
	Network   string          `json:"network" jsonschema:"pattern=^[0-9A-HJKMNP-TV-Z]{26}$" jsonschema_description:"The network's id."`
	Name      string          `json:"name" jsonschema:"pattern=^[a-z]([a-z0-9-]{0\\,10}[a-z0-9])?$" jsonschema_description:"The network's name. The interface is called wg-<name>."`
	Revision  string          `json:"revision" jsonschema:"minLength=1,maxLength=128" jsonschema_description:"Stands for these settings. The host keeps it and answers it, without a meaning for itself."`
	Address   netip.Prefix    `json:"address" jsonschema_description:"The host's address in the network, with the length of the range."`
	Port      uint16          `json:"port" jsonschema:"minimum=1024,maximum=65535"`
	MTU       int             `json:"mtu" jsonschema:"minimum=1280,maximum=1420"`
	RetireKey string          `json:"retireKey,omitempty" jsonschema:"pattern=^[A-Za-z0-9+/]{43}=$" jsonschema_description:"A public key the host must not use any more. If it does, it makes a new pair."`
	Cut       bool            `json:"cut,omitempty" jsonschema_description:"Only take away the peers that are not in the list."`
	Peers     []InterfacePeer `json:"peers" jsonschema:"maxItems=163"`
}

// InterfacePeer is a host or a device that an interface has a connection to.
type InterfacePeer struct {
	Name      string         `json:"name" jsonschema:"minLength=1" jsonschema_description:"The name of the host or device, for people."`
	PublicKey string         `json:"publicKey" jsonschema:"pattern=^[A-Za-z0-9+/]{43}=$"`
	Address   netip.Addr     `json:"address" jsonschema_description:"Its address in the network, the only one it may use."`
	Endpoint  netip.AddrPort `json:"endpoint,omitzero" jsonschema_description:"Where it is reached; left out when it has to connect by itself."`
	Keepalive uint16         `json:"keepalive,omitempty" jsonschema_description:"Seconds between two packets that keep firewalls on the way open; none when left out."`
}

// InterfaceApplied is the output of wireguard.interface.apply.
type InterfaceApplied struct {
	Network   string `json:"network"`
	PublicKey string `json:"publicKey" jsonschema_description:"The host's public key. The private one stays on the host."`
	Revision  string `json:"revision" jsonschema_description:"The revision the host holds now; empty after a cut."`
}

// InterfaceRemoveInput is the input of wireguard.interface.remove.
type InterfaceRemoveInput struct {
	core.Guarded
	Network string `json:"network" jsonschema:"pattern=^[0-9A-HJKMNP-TV-Z]{26}$" jsonschema_description:"The network's id."`
	Name    string `json:"name,omitempty" jsonschema:"pattern=^[a-z]([a-z0-9-]{0\\,10}[a-z0-9])?$" jsonschema_description:"The network's name, by which the host finds it when its own record cannot be read."`
}

// InterfaceRemoved is the output of wireguard.interface.remove.
type InterfaceRemoved struct {
	Network string `json:"network"`
}

// HostCheckInput is the input of wireguard.host.check: the network that the
// host shall join, as far as it is known.
type HostCheckInput struct {
	Name  string       `json:"name,omitempty" jsonschema:"pattern=^[a-z]([a-z0-9-]{0\\,10}[a-z0-9])?$"`
	Range netip.Prefix `json:"range,omitzero"`
	Port  uint16       `json:"port,omitempty" jsonschema:"minimum=1024,maximum=65535"`
}

// HostCheck is the output of wireguard.host.check.
type HostCheck struct {
	Kernel    string         `json:"kernel" jsonschema:"enum=yes,enum=container,enum=no" jsonschema_description:"Whether the kernel has WireGuard. container: this host is a container, and the machine it runs on has not loaded it."`
	Addresses []HostAddress  `json:"addresses" jsonschema_description:"Its addresses, without those of loopback, WireGuard, Tailscale and Docker's networks."`
	Families  []string       `json:"families" jsonschema:"enum=ipv4,enum=ipv6" jsonschema_description:"The address families it has a default route for."`
	UDPPorts  []uint16       `json:"udpPorts" jsonschema:"maxItems=64" jsonschema_description:"The UDP ports in use from the asked one on."`
	Docker    string         `json:"docker" jsonschema:"enum=absent,enum=present,enum=silent"`
	Firewall  FirewallState  `json:"firewall"`
	Taken     []netip.Prefix `json:"taken" jsonschema_description:"The networks it uses, and as /32 the addresses it has to go on reaching."`
	Problems  []Problem      `json:"problems" jsonschema_description:"What keeps it from joining the asked network. wireguard.port_in_use keeps it from nothing, since it gets another port, and says who has the asked one."`
	Networks  []HeldNetwork  `json:"networks" jsonschema_description:"The networks it holds."`
}

// HostAddress is an address of a host.
type HostAddress struct {
	Interface string       `json:"interface"`
	Address   netip.Prefix `json:"address" jsonschema_description:"With the length of its network."`
	MTU       int          `json:"mtu" jsonschema_description:"Of the interface."`
	Default   bool         `json:"default" jsonschema_description:"Whether the default route leaves through the interface."`
}

// Problem is a reason why a host cannot join a network.
type Problem struct {
	Code   string `json:"code" jsonschema_description:"Such as wireguard.range_in_use."`
	Detail string `json:"detail" jsonschema_description:"In words."`
}

// HeldNetwork is a network a host holds.
type HeldNetwork struct {
	Network     string `json:"network" jsonschema_description:"The network's id."`
	Name        string `json:"name"`
	SSHSessions int    `json:"sshSessions" jsonschema_description:"How many SSH sessions to the host run through it."`
}

// HostStatus is the output of wireguard.host.status.
type HostStatus struct {
	Addresses  []HostAddress   `json:"addresses" jsonschema_description:"As wireguard.host.check lists them; none from a host without a network and without a WireGuard interface."`
	Families   []string        `json:"families" jsonschema:"enum=ipv4,enum=ipv6" jsonschema_description:"The address families it has a default route for."`
	Docker     string          `json:"docker" jsonschema:"enum=absent,enum=present,enum=silent"`
	Firewall   FirewallState   `json:"firewall"`
	Networks   []NetworkStatus `json:"networks" jsonschema_description:"The networks it holds."`
	StrayRules []StrayRule     `json:"strayRules" jsonschema_description:"Darkpanel's firewall rules of WireGuard networks that it does not hold."`
	Unmanaged  []Unmanaged     `json:"unmanaged" jsonschema_description:"WireGuard interfaces made outside Darkpanel."`
}

// FirewallState is whether a host has UFW.
type FirewallState struct {
	Installed bool `json:"installed"`
	Active    bool `json:"active"`
}

// NetworkStatus is a network as a host holds it.
type NetworkStatus struct {
	Network    string       `json:"network" jsonschema_description:"The network's id."`
	Name       string       `json:"name"`
	Foreign    bool         `json:"foreign" jsonschema_description:"Whether the host's record of it was made for another host, of which this one is a copy."`
	Revision   string       `json:"revision" jsonschema_description:"The revision it was last given; empty after a cut."`
	PublicKey  string       `json:"publicKey" jsonschema_description:"The public key it uses."`
	Address    netip.Prefix `json:"address"`
	Port       uint16       `json:"port"`
	MTU        int          `json:"mtu"`
	State      string       `json:"state" jsonschema:"enum=up,enum=missing,enum=different" jsonschema_description:"Whether the interface is as the record has it."`
	Difference string       `json:"difference" jsonschema_description:"In what it differs, in words."`
	BootUnit   bool         `json:"bootUnit" jsonschema_description:"Whether the unit that brings it back at boot is as this version of Darkpanel writes it, turned on and active."`
	HasUnit    bool         `json:"hasUnit" jsonschema_description:"Whether that unit has a file at all. An uninstall takes it away, with the firewall rules."`
	PathMTU    int          `json:"pathMtu" jsonschema_description:"The smallest MTU of the interfaces through which it reaches its peers; 0 without a peer that has an address."`
	PortOpen   string       `json:"portOpen" jsonschema:"enum=yes,enum=no,enum=unknown" jsonschema_description:"Whether the firewall lets the peers in to the port."`
	Rules      RuleStates   `json:"rules"`
	Peers      []PeerStatus `json:"peers"`
}

// RuleStates are the firewall rules of a network on a host.
type RuleStates struct {
	Port    string `json:"port" jsonschema:"enum=held,enum=other,enum=part,enum=changed,enum=missing" jsonschema_description:"The rule for the UDP port. other: another rule of the host has the same content; part: it is there for IPv4 or for IPv6 alone; changed: it is there with another content, such as the port of before."`
	Hosts   string `json:"hosts" jsonschema:"enum=held,enum=other,enum=part,enum=changed,enum=missing" jsonschema_description:"The rule that lets hosts in to every port."`
	Devices string `json:"devices" jsonschema:"enum=held,enum=other,enum=part,enum=changed,enum=missing" jsonschema_description:"The rule that lets devices in to every port."`
}

// PeerStatus is a peer as the kernel has it.
type PeerStatus struct {
	PublicKey    string         `json:"publicKey"`
	Endpoint     netip.AddrPort `json:"endpoint,omitzero" jsonschema_description:"Where the kernel reaches it; left out when it does not know."`
	HandshakeAge *int64         `json:"handshakeAge" jsonschema:"nullable" jsonschema_description:"Seconds since the last session began; null without one."`
	RX           uint64         `json:"rx" jsonschema_description:"The bytes received from it since the interface was made."`
	TX           uint64         `json:"tx" jsonschema_description:"The bytes sent to it since the interface was made."`
}

// StrayRule is a firewall rule that belongs to no network of the host.
type StrayRule struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}
