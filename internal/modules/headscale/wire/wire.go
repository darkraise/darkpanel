// Package wire holds the inputs and outputs of the headscale module's actions and reads, which the agent, the
// controller and other modules share.
package wire

import (
	"strings"
	"time"
)

// The phases of a server.
const (
	PhaseCreating = "creating"
	PhaseReady    = "ready"
	PhaseUpdating = "updating"
)

// How devices reach a server.
const (
	ProxyNPM = "npm" // through a proxy host of Nginx Proxy Manager that belongs to this module
	ProxyOwn = "own" // through a proxy of the admin's
)

// What the server's container does.
const (
	ContainerRunning    = "running"
	ContainerStopped    = "stopped"
	ContainerRestarting = "restarting" // it ends again and again
	ContainerMissing    = "missing"
)

// Who stopped the container for a while.
const (
	BusyBackup  = "backup"
	BusyRestore = "restore"
)

// What the server says to the API key that Darkpanel holds.
const (
	KeyOK       = "ok"
	KeyExpiring = "expiring"
	KeyRefused  = "refused"
	KeyUnknown  = "unknown" // the server does not answer
)

// What a server's public name leads to, beside the states of a probe (control.State).
const (
	PublicUnknown     = "unknown"     // not checked yet
	PublicCloudflare  = "cloudflare"  // the probe failed at Cloudflare's proxy
	PublicUnpublished = "unpublished" // Nginx Proxy Manager has no proxy host for it, or one that is turned off
)

// What happened to a relay that the server lists.
const (
	DriftChanged = "changed" // it has another name or certificate now
	DriftGone    = "gone"
)

// Where a host of the fleet stands towards a server.
const (
	HostJoined    = "joined"
	HostReady     = "ready"     // it can join
	HostMissing   = "missing"   // Tailscale is not installed there
	HostElsewhere = "elsewhere" // it is signed in to another server, or to an earlier one of this name
	HostStarting  = "starting"
	HostOffline   = "offline"
	HostOld       = "old" // its agent does not know the module
	HostOff       = "off" // the Tailscale module is off there
)

// What an admin should know before a host joins or leaves.
const (
	NoteSSH              = "ssh"              // Tailscale SSH is on, so the server's policy decides who gets a shell
	NoteController       = "controller"       // the controller runs there
	NoteServerHost       = "serverHost"       // the Headscale server runs there
	NoteClient           = "client"           // its Tailscale loses its addresses when it restarts while the server is down
	NoteExpired          = "expired"          // its sign-in at another server ended, and could still be renewed there
	NoteAgentOverTailnet = "agentOverTailnet" // its agent last reached the controller through this network
)

// Facts is what both the host of a server and the controller's list say of it.
type Facts struct {
	Deployed    bool       `json:"deployed" jsonschema_description:"Whether the host runs a Headscale server. Without one the facts about it are empty."`
	Phase       string     `json:"phase" jsonschema:"enum=,enum=creating,enum=ready,enum=updating" jsonschema_description:"creating: it is being set up; updating: it is being updated."`
	URL         string     `json:"url" jsonschema_description:"Where devices sign in, such as https://hs.example.com."`
	Domain      string     `json:"domain" jsonschema_description:"The server's name."`
	BaseDomain  string     `json:"baseDomain" jsonschema_description:"What the names of its devices end in."`
	Address     string     `json:"address" jsonschema_description:"The address on its host where the server listens, at port 8080."`
	Proxy       string     `json:"proxy" jsonschema:"enum=,enum=npm,enum=own" jsonschema_description:"npm: Darkpanel publishes it through Nginx Proxy Manager; own: a proxy of yours does."`
	Container   string     `json:"container" jsonschema:"enum=,enum=running,enum=stopped,enum=restarting,enum=missing" jsonschema_description:"restarting: it ends again and again; missing: it is gone, though nobody removed the server."`
	Busy        string     `json:"busy" jsonschema:"enum=,enum=backup,enum=restore" jsonschema_description:"What the server is stopped for; empty when it is not."`
	Healthy     bool       `json:"healthy" jsonschema_description:"Whether the server answers on its host."`
	ServerKey   string     `json:"serverKey" jsonschema_description:"The server's public key. A name leads to this server only when it shows this key."`
	Version     string     `json:"version" jsonschema_description:"The release of Headscale it runs, such as 0.29.9."`
	Key         string     `json:"key" jsonschema:"enum=,enum=ok,enum=expiring,enum=refused,enum=unknown" jsonschema_description:"The API key that Darkpanel holds and renews by itself. expiring: a renewal is due, since it ends soon or an older key is still to be deleted; unknown: the server does not answer."`
	KeyExpires  *time.Time `json:"keyExpires" jsonschema:"nullable" jsonschema_description:"When that key expires."`
	Nodes       *int       `json:"nodes" jsonschema:"nullable" jsonschema_description:"How many devices it knows; null while it does not answer."`
	NodesOnline *int       `json:"nodesOnline" jsonschema:"nullable" jsonschema_description:"How many of them are connected; null while it does not answer."`
	CacheLine   *bool      `json:"cacheLine" jsonschema:"nullable" jsonschema_description:"Whether its policy lets a device keep its addresses when it restarts while the server is down; null while it does not answer."`
	Relays      []Relay    `json:"relays" jsonschema_description:"The DERP servers of the fleet that its devices use."`
}

// Relay is a DERP server of the fleet in a Headscale server's list of relays.
type Relay struct {
	HostID   string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host that runs the relay."`
	RegionID int    `json:"regionId" jsonschema:"minimum=900,maximum=999" jsonschema_description:"The id of its region, 900 to 999."`
	Code     string `json:"code" jsonschema:"maxLength=32" jsonschema_description:"The code of its region, such as home."`
	Name     string `json:"name" jsonschema:"maxLength=64" jsonschema_description:"The name of its region."`
	HostName string `json:"hostName" jsonschema:"maxLength=253" jsonschema_description:"The relay's DNS name, or its public IP address."`
	IPv4     string `json:"ipv4,omitempty" jsonschema_description:"Its IPv4 address, when devices are not to look the name up."`
	IPv6     string `json:"ipv6,omitempty" jsonschema_description:"Its IPv6 address, when devices are not to look the name up."`
	CertName string `json:"certName,omitempty" jsonschema_description:"The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it."`
}

// StatusInput is the input of headscale.server.status.
type StatusInput struct{}

// Status is the output of headscale.server.status, and of what changes the server itself.
type Status struct {
	Facts
	Network     string     `json:"network" jsonschema_description:"The Docker network of the server, which a proxy in a container has to join."`
	Image       string     `json:"image" jsonschema_description:"The image it runs."`
	PinnedImage string     `json:"pinnedImage" jsonschema_description:"The image that this release of Darkpanel runs. An update is due when it is another one."`
	Users       *int       `json:"users" jsonschema:"nullable" jsonschema_description:"How many users it knows; null while it does not answer."`
	RelaysFrom  *time.Time `json:"relaysFrom" jsonschema:"nullable" jsonschema_description:"When the list of Tailscale's public relays was read; null when the devices do not use them."`
	LastError   string     `json:"lastError" jsonschema_description:"Why the server does not run, such as the last line of its log; at most 300 characters."`
	DataMissing bool       `json:"dataMissing" jsonschema_description:"Whether the server's data is gone too, so that it cannot be started again before a backup is restored."`
	OtherConfig bool       `json:"otherConfig" jsonschema_description:"Whether the server runs with other relays or settings than Darkpanel gave it, such as those of a restored backup. A restart puts that right."`
	KeptData    *KeptData  `json:"keptData" jsonschema:"nullable" jsonschema_description:"What an earlier server left on this host; null when that is nothing."`
}

// Update is the release that an update would bring, "" when the server runs the pinned one.
func (s Status) Update() string {
	if !s.Deployed || s.Image == s.PinnedImage {
		return ""
	}
	return ReleaseOf(s.PinnedImage)
}

// ReleaseOf is the release that an image reference of the module names, such as "0.29.9".
func ReleaseOf(image string) string {
	name, _, _ := strings.Cut(image, "@")
	return name[strings.LastIndexByte(name, ':')+1:]
}

// KeptData is a volume without a server, or the copy from before its last update that is left without the volume.
type KeptData struct {
	Domain  string `json:"domain" jsonschema_description:"The name of the server it belongs to; empty when it does not say."`
	Version string `json:"version" jsonschema_description:"The release of Headscale that wrote it."`
	Usable  bool   `json:"usable" jsonschema_description:"Whether this release of Darkpanel can run a server on it."`
	Reason  string `json:"reason" jsonschema_description:"Why it cannot."`
}

// RunInput is the input of headscale.server.run.
type RunInput struct {
	Domain      string `json:"domain" jsonschema:"maxLength=253" jsonschema_description:"The server's name, a lower-case DNS name. It cannot be changed later."`
	BaseDomain  string `json:"baseDomain,omitempty" jsonschema:"maxLength=253" jsonschema_description:"What the names of its devices end in; tailnet.internal when absent. It cannot be changed later."`
	UseExisting bool   `json:"useExisting,omitempty" jsonschema_description:"Take over the data that an earlier server of this name left, with its devices, keys, policy and relays."`
}

// Run is the output of headscale.server.run.
type Run struct {
	URL       string `json:"url" jsonschema_description:"Where devices sign in once the name is published."`
	Address   string `json:"address" jsonschema_description:"The address on the host where the server listens, at port 8080."`
	Network   string `json:"network" jsonschema_description:"The Docker network it is in."`
	Container string `json:"container" jsonschema_description:"The name of its container."`
}

// RestartInput is the input of headscale.server.restart, whose output is a Status.
type RestartInput struct{}

// RemoveInput is the input of headscale.server.remove.
type RemoveInput struct {
	DeleteData bool `json:"deleteData,omitempty" jsonschema_description:"Also delete the data: every device would have to be signed in again. It is kept when absent."`
}

// Removed is the output of headscale.server.remove.
type Removed struct {
	Domain     string `json:"domain" jsonschema_description:"The name of the server that is gone."`
	KeptVolume string `json:"keptVolume" jsonschema_description:"The volume that still holds its data; empty when that was deleted too."`
}

// DataDeleteInput is the input of headscale.data.delete.
type DataDeleteInput struct{}

// DataDeleted is the output of headscale.data.delete.
type DataDeleted struct {
	Volume string `json:"volume" jsonschema_description:"The volume that is gone."`
}

// UpdateInput is the input of headscale.server.update.
type UpdateInput struct{}

// Updated is the output of headscale.server.update.
type Updated struct {
	From string `json:"from" jsonschema_description:"The release before, such as 0.29.8."`
	To   string `json:"to" jsonschema_description:"The release that runs now."`
}

// RelaysInput is the input of headscale.relays.apply.
type RelaysInput struct {
	Tailscale bool    `json:"tailscale" jsonschema_description:"Whether devices may use Tailscale's public relays."`
	Relays    []Relay `json:"relays" jsonschema:"maxItems=100" jsonschema_description:"The DERP servers of the fleet they may use. Without Tailscale's relays at least one."`
}

// Relays is the output of headscale.relays.apply and headscale.relays.set.
type Relays struct {
	Relays     []Relay    `json:"relays" jsonschema_description:"The DERP servers of the fleet that devices use now."`
	RelaysFrom *time.Time `json:"relaysFrom" jsonschema:"nullable" jsonschema_description:"When the list of Tailscale's public relays was read; null when the devices do not use them."`
}

// APIKeyInput is the input of headscale.apikey.renew.
type APIKeyInput struct {
	Force bool `json:"force,omitempty" jsonschema_description:"Renew a key that is accepted and has more than 30 days left too."`
}

// OlderKeyLeft begins why a renewal failed after which Darkpanel's own key is a good one: only another key, which has to
// go, is still at the server.
const OlderKeyLeft = "an API key that has to go is still there, and the next renewal deletes it: "

// APIKey is the output of headscale.apikey.renew, which never tells the key.
type APIKey struct {
	Renewed bool      `json:"renewed" jsonschema_description:"Whether there is a new key; false when the one before was still good."`
	Expires time.Time `json:"expires" jsonschema_description:"When the key that Darkpanel holds now expires."`
}

// UserListInput is the input of headscale.user.list.
type UserListInput struct{}

// Users is the output of headscale.user.list.
type Users struct {
	Users     []User `json:"users" jsonschema_description:"The users by name."`
	Truncated bool   `json:"truncated" jsonschema_description:"Whether there are more than the 1,000 listed."`
}

// User is somebody whose laptops and phones are in the network.
type User struct {
	ID        string    `json:"id" jsonschema_description:"The user's id."`
	Name      string    `json:"name" jsonschema_description:"The user's name, which the policy writes with an @ after it."`
	Devices   int       `json:"devices" jsonschema_description:"How many devices belong to the user."`
	CreatedAt time.Time `json:"createdAt" jsonschema_description:"When the user was added."`
}

// UserCreateInput is the input of headscale.user.create, whose output is the User.
type UserCreateInput struct {
	Name string `json:"name" jsonschema:"maxLength=31" jsonschema_description:"A lower-case letter, then at most 30 lower-case letters, digits or hyphens."`
}

// UserInput is the input of headscale.user.delete, whose output is the User that is gone.
type UserInput struct {
	User string `json:"user" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The user's id."`
}

// NodeListInput is the input of headscale.node.list.
type NodeListInput struct{}

// Nodes is the output of headscale.node.list.
type Nodes struct {
	Nodes     []Node `json:"nodes" jsonschema_description:"The devices by name."`
	Truncated bool   `json:"truncated" jsonschema_description:"Whether there are more than the 1,000 listed."`
}

// Node is a device of the network.
type Node struct {
	ID        string     `json:"id" jsonschema_description:"The device's id."`
	Name      string     `json:"name" jsonschema_description:"Its name in the network."`
	Hostname  string     `json:"hostname" jsonschema_description:"The name it gives itself."`
	User      string     `json:"user" jsonschema_description:"The name of the user it belongs to; empty for a device with tags."`
	Tags      []string   `json:"tags" jsonschema_description:"Its tags; empty for a device that belongs to a user."`
	Addresses []string   `json:"addresses" jsonschema_description:"Its addresses in the network, IPv4 first."`
	NodeKey   string     `json:"nodeKey" jsonschema_description:"Its public key, which changes when it signs in again."`
	Online    bool       `json:"online" jsonschema_description:"Whether it is connected to the server."`
	LastSeen  *time.Time `json:"lastSeen" jsonschema:"nullable" jsonschema_description:"When it was last connected; null when the server does not know."`
	Expires   *time.Time `json:"expires" jsonschema:"nullable" jsonschema_description:"When it has to sign in again, or had to; null for never."`
	Routes    []Route    `json:"routes" jsonschema_description:"The networks it offers a way to or is allowed to, without the internet as a whole."`
	ExitNode  ExitNode   `json:"exitNode" jsonschema_description:"Whether other devices may reach the internet through it."`
	CreatedAt time.Time  `json:"createdAt" jsonschema_description:"When it first signed in."`
}

// Route is a network that a device offers a way to.
type Route struct {
	Prefix   string `json:"prefix" jsonschema_description:"The network, such as 10.0.0.0/24."`
	Approved bool   `json:"approved" jsonschema_description:"Whether an admin allowed it."`
	Serving  bool   `json:"serving" jsonschema_description:"Whether other devices use this device for it now."`
}

// ExitNode is whether a device offers itself as a way to the internet.
type ExitNode struct {
	Offered  bool `json:"offered" jsonschema_description:"Whether the device offers it."`
	Approved bool `json:"approved" jsonschema_description:"Whether an admin allowed it."`
}

// NodeInput is the input of headscale.node.expire and headscale.node.delete, whose output is the Node, as it was when it
// is gone.
type NodeInput struct {
	Node string `json:"node" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The device's id."`
}

// NodeRenameInput is the input of headscale.node.rename, whose output is the Node.
type NodeRenameInput struct {
	Node string `json:"node" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The device's id."`
	Name string `json:"name" jsonschema:"maxLength=63" jsonschema_description:"Its new name: lower-case letters, digits and hyphens, at most 63."`
}

// NodeTagsInput is the input of headscale.node.set-tags, whose output is the Node.
type NodeTagsInput struct {
	Node string   `json:"node" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The device's id."`
	Tags []string `json:"tags" jsonschema:"minItems=1,maxItems=50" jsonschema_description:"All tags it shall have, each tag:<name> and in the policy's tagOwners. A device of a user no longer belongs to the user then."`
}

// NodeRoutesInput is the input of headscale.node.set-routes, whose output is the Node.
type NodeRoutesInput struct {
	Node   string   `json:"node" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The device's id."`
	Routes []string `json:"routes" jsonschema:"maxItems=100" jsonschema_description:"All networks it may offer a way to, such as 10.0.0.0/24; empty for none. 0.0.0.0/0 and ::/0 go together and stand for the internet."`
}

// NodeExpiryInput is the input of headscale.node.set-expiry, whose output is the Node.
type NodeExpiryInput struct {
	Node    string     `json:"node" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The device's id."`
	Expires *time.Time `json:"expires" jsonschema:"nullable" jsonschema_description:"When it has to sign in again; null for never."`
}

// NodeRegisterInput is the input of headscale.node.register.
type NodeRegisterInput struct {
	Code       string `json:"code" jsonschema:"maxLength=512" jsonschema_description:"The code that the device shows, or the whole link."`
	User       string `json:"user" jsonschema:"maxLength=31" jsonschema_description:"The name of the user it shall belong to."`
	CreateUser bool   `json:"createUser,omitempty" jsonschema_description:"Add the user first."`
}

// Registered is the output of headscale.node.register.
type Registered struct {
	Node
	Again bool `json:"again" jsonschema_description:"Whether the server knew the device before. It keeps its name and its addresses then."`
}

// KeyListInput is the input of headscale.key.list.
type KeyListInput struct{}

// JoinKeys is the output of headscale.key.list.
type JoinKeys struct {
	Keys      []JoinKey `json:"keys" jsonschema_description:"The keys, the newest first."`
	Truncated bool      `json:"truncated" jsonschema_description:"Whether there are more than the 1,000 listed."`
}

// JoinKey is a key that signs devices in, without its text.
type JoinKey struct {
	ID        string    `json:"id" jsonschema_description:"The key's id."`
	Prefix    string    `json:"prefix" jsonschema_description:"Its first characters."`
	User      string    `json:"user" jsonschema_description:"The name of the user whose devices it signs in; empty for a key with tags."`
	Tags      []string  `json:"tags" jsonschema_description:"The tags of the devices it signs in; empty for a key of a user."`
	Reusable  bool      `json:"reusable" jsonschema_description:"Whether it works more than once."`
	Ephemeral bool      `json:"ephemeral" jsonschema_description:"Whether a device that signed in with it is removed when it goes offline."`
	Used      bool      `json:"used" jsonschema_description:"Whether a device has signed in with it."`
	Expires   time.Time `json:"expires" jsonschema_description:"When it stops working."`
	CreatedAt time.Time `json:"createdAt" jsonschema_description:"When it was made."`
}

// KeyCreateInput is the input of headscale.key.create.
type KeyCreateInput struct {
	Tags             []string `json:"tags,omitempty" jsonschema:"maxItems=50" jsonschema_description:"The tags of the devices it signs in, each tag:<name> and in the policy's tagOwners. Give these or a user."`
	User             string   `json:"user,omitempty" jsonschema:"maxLength=31" jsonschema_description:"The name of the user whose devices it signs in."`
	Reusable         bool     `json:"reusable,omitempty" jsonschema_description:"Let it work more than once."`
	Ephemeral        bool     `json:"ephemeral,omitempty" jsonschema_description:"Remove a device that signed in with it once it has been offline for 30 minutes."`
	ExpiresInSeconds int      `json:"expiresInSeconds" jsonschema:"minimum=300,maximum=7776000" jsonschema_description:"How long it works: 5 minutes to 90 days."`
	ForHost          string   `json:"forHost,omitempty" jsonschema_description:"Id of the host of the fleet that signs in with it, so that keys for several hosts can be made side by side."`
}

// NewJoinKey is the output of headscale.key.create.
type NewJoinKey struct {
	JoinKey
	Key string `json:"key" secret:"true" jsonschema_description:"The key itself, which is told this once."`
}

// KeyRevokeInput is the input of headscale.key.revoke.
type KeyRevokeInput struct {
	Key string `json:"key" jsonschema:"pattern=^[0-9]{1\\,20}$" jsonschema_description:"The key's id."`
}

// KeyRevoked is the output of headscale.key.revoke.
type KeyRevoked struct {
	ID string `json:"id" jsonschema_description:"The id of the key, which the server no longer knows."`
}

// PolicyInput is the input of headscale.policy.get.
type PolicyInput struct{}

// Policy is the output of headscale.policy.get and headscale.policy.set.
type Policy struct {
	Text      string    `json:"text" jsonschema_description:"The access policy, as HuJSON."`
	Hash      string    `json:"hash" jsonschema_description:"Stands for this text; headscale.policy.set takes it as base."`
	UpdatedAt time.Time `json:"updatedAt" jsonschema_description:"When it was stored."`
	Tags      []string  `json:"tags" jsonschema_description:"The tags a device can have: the names in its tagOwners."`
	CacheLine bool      `json:"cacheLine" jsonschema_description:"Whether it lets a device keep its addresses when it restarts while the server is down."`
}

// PolicySetInput is the input of headscale.policy.set.
type PolicySetInput struct {
	Base         string `json:"base" jsonschema_description:"The hash of the policy that the change starts from. The change is refused when the server holds another one."`
	Text         string `json:"text,omitempty" jsonschema:"maxLength=262144" jsonschema_description:"The new policy, as HuJSON of at most 256 KiB. Give this or addCacheLine."`
	AddCacheLine bool   `json:"addCacheLine,omitempty" jsonschema_description:"Add the line to the present policy that lets a device keep its addresses when it restarts while the server is down."`
}

// DeployInput is the input of headscale.server.deploy.
type DeployInput struct {
	HostID      string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host to run the server on. Whoever controls it controls the network of every host that joins."`
	Domain      string `json:"domain" jsonschema:"maxLength=253" jsonschema_description:"The server's name, a lower-case DNS name whose record points at this host. It cannot be changed later."`
	BaseDomain  string `json:"baseDomain,omitempty" jsonschema:"maxLength=253" jsonschema_description:"What the names of its devices end in; tailnet.internal when absent. It cannot be changed later."`
	Proxy       string `json:"proxy" jsonschema:"enum=npm,enum=own" jsonschema_description:"npm: publish it through Nginx Proxy Manager on this host; own: a proxy of yours on this host will."`
	UseExisting bool   `json:"useExisting,omitempty" jsonschema_description:"Take over the data that an earlier server of this name left, with its devices, keys, policy and relays."`
}

// Deployed is the output of headscale.server.deploy and headscale.server.publish.
type Deployed struct {
	URL string `json:"url" jsonschema_description:"Where devices sign in."`
}

// HostInput is the input of headscale.server.publish, headscale.server.unpublish, headscale.server.check and
// headscale.host.list.
type HostInput struct {
	HostID string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host that runs the server."`
}

// Unpublished is the output of headscale.server.unpublish.
type Unpublished struct {
	Domain string `json:"domain" jsonschema_description:"The name that Nginx Proxy Manager no longer serves."`
}

// RelaysSetInput is the input of headscale.relays.set.
type RelaysSetInput struct {
	HostID    string        `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host that runs the server."`
	Tailscale bool          `json:"tailscale" jsonschema_description:"Whether devices may use Tailscale's public relays."`
	Relays    []RelayChoice `json:"relays" jsonschema:"maxItems=100" jsonschema_description:"The DERP servers of the fleet they may use. Without Tailscale's relays at least one."`
}

// RelayChoice is a DERP server of the fleet and the region it becomes.
type RelayChoice struct {
	HostID   string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host that runs the relay."`
	RegionID int    `json:"regionId" jsonschema:"minimum=900,maximum=999" jsonschema_description:"The id of its region, 900 to 999."`
	Code     string `json:"code" jsonschema:"maxLength=32" jsonschema_description:"The code of its region, such as home."`
	Name     string `json:"name" jsonschema:"maxLength=64" jsonschema_description:"The name of its region."`
}

// JoinInput is the input of headscale.host.join.
type JoinInput struct {
	ServerHostID string   `json:"serverHostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host that runs the server."`
	HostID       string   `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host to sign in."`
	Tags         []string `json:"tags" jsonschema:"minItems=1,maxItems=50" jsonschema_description:"The tags it gets, each tag:<name> and in the policy's tagOwners."`
	Install      bool     `json:"install,omitempty" jsonschema_description:"Install Tailscale first."`
}

// Joined is the output of headscale.host.join.
type Joined struct {
	DNSName   string   `json:"dnsName" jsonschema_description:"The host's name in the network."`
	Addresses []string `json:"addresses" jsonschema_description:"Its addresses in the network, IPv4 first."`
}

// ServerListInput is the input of headscale.server.list.
type ServerListInput struct{}

// Servers is the output of headscale.server.list.
type Servers struct {
	Servers []Server `json:"servers" jsonschema_description:"The hosts with a Headscale server or the data of one, by name."`
}

// Server is what the controller last read of a host's server, and the output of headscale.server.check.
type Server struct {
	HostID   string `json:"hostId" jsonschema_description:"Id of the host."`
	Host     string `json:"host" jsonschema_description:"The host's name."`
	Online   bool   `json:"online" jsonschema_description:"Whether the host is connected now. The facts of one that is not are the last ones known."`
	Off      bool   `json:"off" jsonschema_description:"Whether the module is turned off there. The server runs on then, and Darkpanel does not look after it."`
	Recorded bool   `json:"recorded" jsonschema_description:"Whether this controller deployed or published the server."`
	Facts
	UpdateAvailable string     `json:"updateAvailable" jsonschema_description:"The release that an update would bring; empty when there is none."`
	KeptDomain      string     `json:"keptDomain" jsonschema_description:"The name of the server whose data the host kept; empty without any."`
	RelayDrift      []Drift    `json:"relayDrift" jsonschema_description:"The relays in the server's list that are no longer what it says."`
	Public          Public     `json:"public" jsonschema_description:"What the server's name leads to, seen from the controller."`
	CheckedAt       *time.Time `json:"checkedAt" jsonschema:"nullable" jsonschema_description:"When the host was last read; null when it never could be."`
	Error           string     `json:"error" jsonschema_description:"Why the host could not be read the last time; empty when it could."`
}

// Drift is a relay that changed since the server's list was written.
type Drift struct {
	Name  string `json:"name" jsonschema_description:"The relay's name in the list."`
	State string `json:"state" jsonschema:"enum=changed,enum=gone" jsonschema_description:"changed: it has another name or certificate now, and devices refuse it; gone: it no longer exists."`
}

// Public is what a server's name leads to.
type Public struct {
	State     string     `json:"state" jsonschema:"enum=unknown,enum=ok,enum=dns,enum=unreachable,enum=certificate,enum=upgrade,enum=proxy,enum=other,enum=cloudflare,enum=unpublished" jsonschema_description:"unknown: not checked yet; dns: the name does not resolve; unreachable: nothing answers; certificate: it is not valid; upgrade: the proxy drops the upgrade that a device signs in with; proxy: the proxy does not reach the server; other: another program or another server answers; cloudflare: Cloudflare's proxy is in between; unpublished: Nginx Proxy Manager has no proxy host for it, or one that is turned off."`
	Detail    string     `json:"detail" jsonschema_description:"More about it, such as: the certificate expired on 3 Dec 2026."`
	CheckedAt *time.Time `json:"checkedAt" jsonschema:"nullable" jsonschema_description:"When the name was last checked."`
}

// Hosts is the output of headscale.host.list.
type Hosts struct {
	Hosts  []Host `json:"hosts" jsonschema_description:"The enrolled hosts by name."`
	Unread string `json:"unread" jsonschema_description:"Why the server's devices could not be listed, empty when they could. Until then no host has its device's id here, and one that does not answer may lack the note agentOverTailnet."`
}

// Host is where a host of the fleet stands towards a server.
type Host struct {
	HostID string   `json:"hostId" jsonschema_description:"Id of the host."`
	Name   string   `json:"name" jsonschema_description:"The host's name."`
	State  string   `json:"state" jsonschema:"enum=joined,enum=ready,enum=missing,enum=elsewhere,enum=starting,enum=offline,enum=old,enum=off" jsonschema_description:"joined: it is in this network; ready: it can join; missing: Tailscale is not installed; elsewhere: it is signed in to another server, or to an earlier one of this name; starting: Tailscale is still starting; old: its agent does not know the module; off: the Tailscale module is turned off there."`
	Server string   `json:"server" jsonschema_description:"The control server it is signed in to, or was when its sign-in ended there; empty when it is logged out or was not asked."`
	Node   string   `json:"node" jsonschema_description:"Its device's id at this server; empty when it has not joined."`
	Notes  []string `json:"notes" jsonschema_description:"What to know before it joins or leaves. ssh: Tailscale SSH is on, so the server's policy decides who gets a shell; controller: the controller runs there; serverHost: the server itself runs there; client: its Tailscale is older than 1.104 and loses its addresses when it restarts while the server is down; expired: its sign-in at another server ended and could still be renewed there, until it joins; agentOverTailnet: its agent last reached the controller through this network."`
}
